import Cores.Workflow.Rows.Fixtures
import Cores.Workflow.Rows.HeadFailedWhole

/-!
# The engine's CI-settlement wake beside the core's `head_failed` (LEGION's ruling (4) of 2026-12-15)

A CI check fails at the head of task T's own pull request, and two parts of the daemon act on that one
settlement:

- the workflow core, given `head_failed{T, Head, ci}`: a task that implements returns to its first
  implementation step, counted, owing one start of that step's claim (`Rows/HeadFailedWhole.lean`);
- the engine's wake of released pods, `wakeOnSettlement` (`packages/daemon/internal/workflow/wake.go:590-733`
  and `scope.go:431-459` at `infra-3570/cutover-no-stop` b833e401): it wakes the released claim of each worker
  whose step the settlement reaches, with a task naming the failing checks.

Today the wake runs before the settlement applies (`engine.go:441-451`): it reads T's steps as they stood, and no
start the core owes, so the claim the core owes a start for is started twice. LEGION's rule (22:53Z): the wake
reads T's steps after the core applied `head_failed`, and starts no claim the core owes a start for. So it wakes
no claim whose run the core ended and none the core owes, and nobody for a task that implements; the core's
return, carrying the failing checks, is the one start. Nor does it wake a merger for a failure `head_failed`
already carried to the task's work (LEGION, 2026-12-16 00:39Z), even where tasks stand at their merges on one
merger claim (`merger_not_woken`).

`Read` is what the wake reads and `wakeOver` is `wakeOnSettlement` over it. `compose` runs the core's `head_failed`,
then a wake. "A claim the core owes a start for" is read in the core's own terms: each start the apply owes, and
each claim the core's state still holds owed (`State.owed`, until the task is delivered). A start held for its
agent (`State.agentWaiters`) is not one: it has no start row, and it is released only once no task runs at a
step under its agent, so a wake of the running task cannot start it twice; skipping its claim would leave the
running task's worker unwoken. `wakeReleased` cannot stand in for the gate: `Pods.StartQueued` counts only a start
that names no phase (store/wake_take.go:243-252), and the core's start names its phase.

`settle_wake_clauses` proves every clause of `SettleWakeRule` for `ruleWake` but `CarriesRule`, which the copy
fails, since its `HeadFailed` names no check (`Types.lean:487`, `Words.lean:111-113`): `Faults/SettleWakeToday.lean`
proves that on a reachable state, and refutes today's wake, the gate over today's read, the gate over the apply's
effects alone, and the gate that also skips held starts.
-/

namespace Workflow.Rows.SettleWake

open Workflow Workflow.Rows Workflow.Rows.HeadFailed

/-! ## What the wake reads -/

/-- `record.RunningStep`, the fields `settlementWakeRoles` and `tasksOfRole` read. -/
structure RunningStep where
  task : String
  role : String
  phase : Phase
  held : Bool
  deriving DecidableEq, Repr, Inhabited

/-- A claim as `Pods.ClaimByToken` finds it: released or not, and the generation it serves. -/
structure ClaimRead where
  released : Bool
  serving : Int64
  deriving DecidableEq, Repr, Inhabited

/-- What `wakeOnSettlement` reads in the settlement's transaction:

- `head`, the settlement's head; `failing` and `cancelled`, the checks the record names failing and cancelled
  once the settlement applies (wake.go:636);
- `takes`, the gate of wake.go:591-602: the settlement applies at the record's head and changes more than
  skipped runs;
- `prTask`, the pull request's task; `planned`, a stored plan exists; `selected`, the plan holds that task
  (`settlementReachOn`); `taskRunning`, the running steps of that task's scope before the filter of
  scope.go:457;
- the issue's phase at `awaitingChildren`, its hold, the selected task's hold, `record.InWorkflow`, its
  generation and its running steps (`issue.Running`);
- `worker`, the claim token of a role on a task (`RoleWorker` for task "", else `mergeForwardAskedWorker`);
  `claim`, `Pods.ClaimByToken`;
- `queued`, the claims whose start `Pods.StartQueued` finds in the outbox: a start that names no phase and waits
  for no slot (store/wake_take.go:243-252), such as a wake's own, never a phase start such as the core's; and
  `admits`, whether `wakeReleased`'s other gates take the claim. -/
structure Read where
  head : String
  failing : List String
  cancelled : List String
  takes : Bool
  prTask : String
  planned : Bool
  selected : Bool
  awaitingChildren : Bool
  issueHeld : Bool
  taskHeld : Bool
  inWorkflow : Bool
  generation : Int64
  running : List RunningStep
  taskRunning : List RunningStep
  worker : String → String → String
  claim : String → Option ClaimRead
  queued : List String
  admits : String → Bool

/-- A start the wake queues (`wakeRow`): the claim, its role and task, and the checks its task names, the
failing ones and then the cancelled ones (`settlementDetail`, `acceptanceSettled`). -/
structure Wake where
  claim : String
  role : String
  task : String
  checks : List String
  deriving DecidableEq, Repr, Inhabited

/-! ## The wake, as wake.go writes it -/

/-- `record.StepTakesWork` with no hold: the step is not held, and the architect's acceptance is its own turn. -/
def stepTakesWork (step : RunningStep) : Bool := !step.held && step.role != Architect

/-- The loop of `settlementWakeRoles` (wake.go:702-713): each role whose step takes work, once, in step order,
and whether an unheld step stands at the acceptance. -/
def rolesLoop : List RunningStep → List String → Bool → List String × Bool
  | [], roles, accepting => (roles, accepting)
  | step :: rest, roles, accepting =>
    if step.held then rolesLoop rest roles accepting
    else
      rolesLoop rest (if stepTakesWork step && !roles.contains step.role then roles ++ [step.role] else roles)
        (accepting || step.phase == Accepting)

/-- `settlementWakeRoles` (wake.go:696-718). -/
def settlementWakeRoles (inWorkflow held : Bool) (steps : List RunningStep) : List String :=
  if held then []
  else
    let (roles, accepting) := rolesLoop steps [] false
    if accepting && inWorkflow then roles ++ [Architect] else roles

/-- `tasksOfRole` (wake.go:722-733). -/
def tasksOfRole (steps : List RunningStep) (role : String) : List String :=
  let tasks := (steps.filter fun step => step.role == role && !step.held).map (·.task)
  if tasks.isEmpty then [""] else tasks

/-- The role and task of each pass of wake.go:650-651. -/
def pairs (steps : List RunningStep) (roles : List String) : List (String × String) :=
  roles.flatMap fun role => (tasksOfRole steps role).map fun task => (role, task)

/-- wake.go:669-686 and `wakeReleased` (wake.go:1066-1110): Pods finds the claim released, serving the issue's
generation unless it is the architect's, the outbox holds no start of it (`queued`), and `wakeReleased`'s other
gates take it. -/
def takesClaim (r : Read) (queued : List String) (role worker : String) : Bool :=
  match r.claim worker with
  | some c => c.released && (role == Architect || c.serving == r.generation) && !queued.contains worker &&
      r.admits worker
  | none => false

/-- The loop of wake.go:650-688, each worker asked once, that wakes no claim `skip` names. -/
def wakeLoop (r : Read) (queued : List String) (skip : String → Bool) :
    List String → List (String × String) → List Wake
  | _, [] => []
  | asked, (role, task) :: rest =>
    if asked.contains (r.worker role task) then wakeLoop r queued skip asked rest
    else if !skip (r.worker role task) && takesClaim r queued role (r.worker role task) then
      { claim := r.worker role task, role, task, checks := r.failing ++ r.cancelled } ::
        wakeLoop r queued skip (asked ++ [r.worker role task]) rest
    else wakeLoop r queued skip (asked ++ [r.worker role task]) rest

/-- `wakeOnSettlement` (wake.go:590-690) over the steps and hold it reads and the starts the outbox holds, waking
no claim `skip` names. -/
def wakeOver (r : Read) (queued : List String) (skip : String → Bool) (steps : List RunningStep) (held : Bool) :
    List Wake :=
  if !r.takes || r.awaitingChildren then []
  else wakeLoop r queued skip [] (pairs steps (settlementWakeRoles r.inWorkflow held steps))

/-! ## Which steps the wake reads -/

/-- `settlementReach` selects the pull request's task (scope.go:431-450). -/
def selects (r : Read) : Bool := r.prTask != "" && r.planned && r.selected

/-- Today's read, made before the settlement applies (wake.go:607-614): the selected task's running steps
under its hold, else the issue's under the issue's hold. -/
def readBefore (r : Read) : List RunningStep × Bool :=
  if selects r then (r.taskRunning.filter (·.task == r.prTask), r.taskHeld) else (r.running, r.issueHeld)

/-- Task `id` as the core's state `s'` holds it. -/
def taskAfter (s' : State) (id : String) : Task := s'.tasks.getD (taskIndex s'.tasks id).1 default

/-- The running step of task `id` in the record the runner writes from the core's state `s'` (`record.RunningOf`):
its step where it stands running or held at a step of its line with no wait, none otherwise. The record holds it
once the apply's start carriers ran (`corerun/workflowcore/carry.go`, `runStarts`): Save leaves a move into a
running step to the carrier of its start (`deferMove`). -/
def stepsOfCore (s' : State) (id : String) : List RunningStep :=
  let t := taskAfter s' id
  if (taskIndex s'.tasks id).2 && (stepAt t t.«at»).2 && t.wait == "" && (t.state == TaskRunning || t.state == TaskHeld) then
    [{ task := id, role := (stepAt t t.«at»).1.role, phase := (stepAt t t.«at»).1.phase, held := t.state == TaskHeld }]
  else []

/-- The read LEGION's rule makes, after the core's apply and its start carriers: the selected task's steps in the
core's state `s'`, under the issue's hold or the task's own there (`TaskScope.standing` keeps the issue's states
over the task's). -/
def readAfter (r : Read) (s' : State) : List RunningStep × Bool :=
  if selects r then (stepsOfCore s' r.prTask, r.issueHeld || (taskAfter s' r.prTask).state == TaskHeld)
  else (r.running, r.issueHeld)

/-! ## The core, then the wake -/

/-- A start the core owes: an `owe_task`, an `await_agent` or an `await_children` (`isStart` of its task). -/
def coreStart (e : Effect) : Bool := isStart e.owe.task e

/-- The claims of the starts the core owes. -/
def owedClaims (effects : List Effect) : List String := (effects.filter coreStart).map (·.owe.claim)

/-- The claims the core's state still owes a start: each task owed to a claim until its delivery
(`State.owed`). -/
def stateOwed (s' : State) : List String := s'.owed.map (·.claim)

/-- The claims the core owes a start for once it applied: each start the apply owes, and each the state holds. -/
def owedBy (core : State × List Effect) : List String := owedClaims core.2 ++ stateOwed core.1

/-- The claims of the runs the core ends (`end_step`). -/
def endedClaims (effects : List Effect) : List String :=
  (effects.filter (·.kind == EffectEndStep)).map (·.step.claim)

/-- The runner raises `head_failed{ci}` for a settlement the record takes at the head of its task's pull
request, a task of the plan (the runner finds it by `TaskOfBranch` on the plan `settlementReach` reads), with a
failing check. -/
def raises (r : Read) : Bool := r.takes && selects r && !r.failing.isEmpty

/-- The `head_failed` the runner raises: the task and the head. -/
def failedOf (r : Read) : HeadFailed := { task := r.prTask, head := r.head, kind := HeadFailedCI }

/-- The core's part of the settlement: `head_failed` where the runner raises it. -/
def coreOf (s : State) (at_ : Core.Time) (r : Read) : State × List Effect :=
  if raises r then step s (NewHeadFailed at_ (failedOf r)) else (s, [])

/-- A settlement wake: what it starts, from the read and the core's output. -/
abbrev WakeFn := Read → State × List Effect → List Wake

/-- Today's wake (wake.go:590): it runs before the core, so it reads the steps before the settlement applies,
and no start the core owes. -/
def todayWake : WakeFn := fun r _ => wakeOver r r.queued (fun _ => false) (readBefore r).1 (readBefore r).2

/-- wake.go's loop run after the core's apply, over the steps read then, without the rule's gate. -/
def loopAfter (r : Read) (core : State × List Effect) : List Wake :=
  wakeOver r r.queued (fun _ => false) (readAfter r core.1).1 (readAfter r core.1).2

/-- LEGION's rule: the wake runs after the core's apply, reads the steps then, and starts no claim the core owes a
start for. -/
def ruleWake : WakeFn := fun r core =>
  wakeOver r r.queued (fun c => (owedBy core).contains c) (readAfter r core.1).1 (readAfter r core.1).2

structure Composed where
  core : State × List Effect
  wakes : List Wake

/-- The settlement: the core's part, then the wake. -/
def compose (wake : WakeFn) (s : State) (at_ : Core.Time) (r : Read) : Composed :=
  { core := coreOf s at_ r, wakes := wake r (coreOf s at_ r) }

def coreStartsOf (c : String) (effects : List Effect) : Nat := effects.countP fun e => coreStart e && e.owe.claim == c

def wakesOf (c : String) (wakes : List Wake) : Nat := wakes.countP (·.claim == c)

/-- The starts of claim `c` across the core and the wake. -/
def startsOf (c : String) (x : Composed) : Nat := coreStartsOf c x.core.2 + wakesOf c x.wakes

/-! ## The rule -/

/-- A CI failure at the current head of a task that implements, which the runner raises. -/
def CIFailure (s : State) (r : Read) : Prop :=
  raises r = true ∧ CurrentHead s (failedOf r) ∧ implements (named s (failedOf r)) = true

instance (s : State) (r : Read) : Decidable (CIFailure s r) := by unfold CIFailure; infer_instance

/-- The record names the claim of the task's step as the core's state `s'` holds it: the worker the wake asks
for the role of that step is the step's claim. After the apply's carriers ran, the start of that step has
opened its run, and `mergeForwardAskedWorker` takes the open run of the task and role first
(merge_forward.go:852-869). That run's claim is the step's claim because the loader and the engine's start both
take it by `StepRunClaim` at the task's place (record.go:1539-1548, workflowcore/line.go:167,
workflow/steps.go:558-569); the carrier's check (`Core.raised`, carry.go:412-431) reads only the entry. -/
def Agrees (r : Read) (s' : State) : Prop :=
  r.worker (stepAt (taskAfter s' r.prTask) (taskAfter s' r.prTask).«at»).1.role r.prTask =
    (stepAt (taskAfter s' r.prTask) (taskAfter s' r.prTask).«at»).1.claim

instance (r : Read) (s' : State) : Decidable (Agrees r s') := by unfold Agrees; infer_instance

/-- The claim of the core's return: that of the task's first implementation step (`returnPlace`). -/
def returnClaim (s : State) (r : Read) : String :=
  (stepAt (named s (failedOf r)) (returnPlace (named s (failedOf r)) 0).1).1.claim

/-- `needle`'s characters stand together in `text`. -/
def infixB (needle : List Char) : List Char → Bool
  | [] => needle.isEmpty
  | c :: cs => needle.isPrefixOf (c :: cs) || infixB needle cs

/-- A start carries the settlement's failing checks: its reason names the failing checks as one labelled list,
and the cancelled ones as another. A bare search for each name would pass the copy's words "a CI check failed"
for a check named "CI". -/
def Carries (r : Read) (e : Effect) : Prop :=
  (r.failing ≠ [] → infixB ("failing: " ++ ", ".intercalate r.failing).toList e.owe.reason.toList = true) ∧
  (r.cancelled ≠ [] → infixB ("cancelled: " ++ ", ".intercalate r.cancelled).toList e.owe.reason.toList = true)

/-- The rule's clauses on a wake:

- for every settlement, the wake starts no claim the core owes a start for (`owedBy`), and wakes every other claim
  as wake.go's loop does when it runs after the core's apply;
- where the core changes nothing and the record's steps of the task are the core's, the wake is today's, less the
  claims the core's state owes;
- for a CI failure at the current head of a task that implements, whose record agrees with the core: the core
  owes a start of one claim, its return's; that claim is started exactly once across the core and the wake, by
  the core; the wake wakes no claim whose run the core ended; and it wakes nobody. -/
def Clauses (wake : WakeFn) : Prop :=
  (∀ (s : State) (at_ : Core.Time) (r : Read),
    let x := compose wake s at_ r
    (∀ w ∈ x.wakes, w.claim ∉ owedBy x.core) ∧
    x.wakes = (loopAfter r x.core).filter fun w => !(owedBy x.core).contains w.claim) ∧
  (∀ (s : State) (at_ : Core.Time) (r : Read), coreOf s at_ r = (s, []) → readAfter r s = readBefore r →
    (compose wake s at_ r).wakes = (todayWake r (s, [])).filter fun w => !(stateOwed s).contains w.claim) ∧
  (∀ (s : State) (at_ : Core.Time) (r : Read), PlanContract s → CIFailure s r → Agrees r (coreOf s at_ r).1 →
    let x := compose wake s at_ r
    (∀ c, c ∈ owedClaims x.core.2 ↔ c = returnClaim s r) ∧
    coreStartsOf (returnClaim s r) x.core.2 = 1 ∧ startsOf (returnClaim s r) x = 1 ∧
    (∀ w ∈ x.wakes, w.claim ∉ endedClaims x.core.2) ∧ x.wakes = [])

/-- The core's start of a CI failure carries the failing checks. -/
def CarriesRule : Prop :=
  ∀ (s : State) (at_ : Core.Time) (r : Read), PlanContract s → CIFailure s r →
    ∀ e ∈ (coreOf s at_ r).2, coreStart e = true → Carries r e

/-- LEGION's rule (4) for the settlement wake `wake`. -/
def SettleWakeRule (wake : WakeFn) : Prop := Clauses wake ∧ CarriesRule

/-! ## The wake's frame: wake.go's loop after the apply, less the claims the core owes -/

theorem wakeLoop_filter (r : Read) (queued : List String) (skip : String → Bool) :
    ∀ (ps : List (String × String)) (asked : List String),
      wakeLoop r queued skip asked ps = (wakeLoop r queued (fun _ => false) asked ps).filter fun w => !skip w.claim
  | [], _ => rfl
  | (role, task) :: rest, asked => by
    have ih := wakeLoop_filter r queued skip rest
    simp only [wakeLoop]
    by_cases ha : asked.contains (r.worker role task) = true
    · simp only [ha, ↓reduceIte]; exact ih asked
    · have ha' : (asked.contains (r.worker role task)) = false := by simpa using ha
      simp only [ha', Bool.false_eq_true, ↓reduceIte, Bool.not_false, Bool.true_and]
      by_cases ht : takesClaim r queued role (r.worker role task) = true
      · by_cases hs : skip (r.worker role task) = true
        · simp [ht, hs, ih]
        · simp [ht, hs, ih]
      · simp [ht, ih]

/-- info: 'Workflow.Rows.SettleWake.wakeLoop_filter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wakeLoop_filter

theorem ruleWake_filter (r : Read) (core : State × List Effect) :
    ruleWake r core = (loopAfter r core).filter fun w => !(owedBy core).contains w.claim := by
  unfold ruleWake loopAfter wakeOver
  split
  · rfl
  · exact wakeLoop_filter r _ _ _ []

/-- info: 'Workflow.Rows.SettleWake.ruleWake_filter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruleWake_filter

/-- Where the core changes nothing and the record's steps of the task are the core's, the rule's wake is
today's, less the claims the core's state owes. -/
theorem unchanged_wakes_as_today (s : State) (at_ : Core.Time) (r : Read) (h : coreOf s at_ r = (s, []))
    (hsame : readAfter r s = readBefore r) :
    (compose ruleWake s at_ r).wakes = (todayWake r (s, [])).filter fun w => !(stateOwed s).contains w.claim := by
  simp only [compose, h, ruleWake_filter, loopAfter, todayWake, hsame, owedBy, owedClaims, List.filter_nil,
    List.map_nil, List.nil_append]

/-- info: 'Workflow.Rows.SettleWake.unchanged_wakes_as_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged_wakes_as_today

/-! ## The core's part of a CI failure: one start, of the return's claim -/

theorem coreOf_failure (s : State) (at_ : Core.Time) (r : Read) (hc : PlanContract s) (h : CIFailure s r) :
    countStarts (named s (failedOf r)).id (coreOf s at_ r).2 = 1 ∧
      ∀ e ∈ (coreOf s at_ r).2, coreStart e = true →
        e.owe.task = (named s (failedOf r)).id ∧ e.owe.claim = returnClaim s r := by
  obtain ⟨hraise, hcur, himp⟩ := h
  have hcore : coreOf s at_ r = step s (NewHeadFailed at_ (failedOf r)) := by simp [coreOf, hraise]
  have hw := head_failed_whole s at_ (failedOf r) hc
  simp only [] at hw
  obtain ⟨-, -, -, -, -, -, -, hs, hwr, -, -, -⟩ := ((hw.2 hcur).2.1 himp)
  rw [hcore]
  generalize step s (NewHeadFailed at_ (failedOf r)) = out at hs hwr ⊢
  have hT : ∀ e ∈ out.2, isStart e.owe.task e = true → e.owe.task = (named s (failedOf r)).id := by
    intro e he hst
    have hpos : 0 < countStarts e.owe.task out.2 := List.countP_pos_iff.mpr ⟨e, he, hst⟩
    rw [hs] at hpos
    by_cases heq : (named s (failedOf r)).id = e.owe.task
    · exact heq.symm
    · simp only [one, heq, ↓reduceIte, Nat.lt_irrefl] at hpos
  refine ⟨by rw [hs]; simp [one], fun e he hst => ⟨hT e he hst, ?_⟩⟩
  have hnw := List.countP_eq_zero.mp hwr e he
  have htask := hT e he hst
  simp only [coreStart] at hst
  rw [htask] at hst
  simp only [wrongStart, specOf, hst, Bool.true_and, Bool.not_eq_true', Bool.not_eq_false] at hnw
  simp only [goodStart, Bool.and_eq_true, beq_iff_eq] at hnw
  exact hnw.1.1.1.1.1.2

/-- info: 'Workflow.Rows.SettleWake.coreOf_failure' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms coreOf_failure

theorem owed_of_failure (s : State) (at_ : Core.Time) (r : Read) (hc : PlanContract s) (h : CIFailure s r) :
    (∀ c, c ∈ owedClaims (coreOf s at_ r).2 ↔ c = returnClaim s r) ∧
      coreStartsOf (returnClaim s r) (coreOf s at_ r).2 = 1 := by
  obtain ⟨hone, hall⟩ := coreOf_failure s at_ r hc h
  generalize (coreOf s at_ r).2 = es at hone hall ⊢
  generalize (named s (failedOf r)).id = id at hone hall
  have hiff : ∀ e ∈ es, (coreStart e && e.owe.claim == returnClaim s r) = isStart id e := by
    intro e he
    cases hst : coreStart e
    · cases hi : isStart id e
      · rfl
      · have htask : e.owe.task = id := by
          simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hi; exact hi.2
        simp only [coreStart, htask, hi] at hst; exact absurd hst (by decide)
    · obtain ⟨htask, hclaim⟩ := hall e he hst
      simp only [coreStart, htask] at hst
      simp [hst, hclaim]
  have hcount : coreStartsOf (returnClaim s r) es = countStarts id es := List.countP_congr fun e he => by
    rw [hiff e he]
  refine ⟨fun c => ⟨fun hc' => ?_, fun hc' => ?_⟩, hcount.trans hone⟩
  · obtain ⟨e, he, rfl⟩ := List.mem_map.mp hc'
    obtain ⟨he, hst⟩ := List.mem_filter.mp he
    exact (hall e he hst).2
  · subst hc'
    obtain ⟨e, he, hst⟩ := List.countP_pos_iff.mp (show 0 < countStarts id es by rw [hone]; decide)
    have hcs : coreStart e = true := by
      have htask : e.owe.task = id := by
        simp only [isStart, Bool.and_eq_true, beq_iff_eq] at hst; exact hst.2
      simp only [coreStart, htask, hst]
    exact List.mem_map.mpr ⟨e, List.mem_filter.mpr ⟨he, hcs⟩, (hall e he hcs).2⟩

/-- info: 'Workflow.Rows.SettleWake.owed_of_failure' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_of_failure

/-! ## The task after `head_failed`: at its first implementation step -/

/-- A current `head_failed` of a task that implements keeps the task's id and line where it was. -/
theorem impl_id_line (s : State) (at_ : Core.Time) (hf : HeadFailed) (hc : PlanContract s) (h : CurrentHead s hf)
    (himp : implements (named s hf) = true) :
    ((headFailed s at_ hf).1.tasks.getD (taskIndex s.tasks hf.task).1 default).id = (named s hf).id ∧
      ((headFailed s at_ hf).1.tasks.getD (taskIndex s.tasks hf.task).1 default).line = (named s hf).line := by
  rw [headFailed_current s at_ hf h]
  obtain ⟨⟨hnd, hsteps, hN⟩, hfirst⟩ := hc
  obtain ⟨hti, hTid⟩ := taskIndex_mem h.1
  have hTmem : named s hf ∈ s.tasks := getD_mem hti
  have hret := returnsToStep_of_contract _ (hsteps _ hTmem) (hfirst _ hTmem) himp (hN _ hTmem) h.2.2.2.2.2
  obtain ⟨hPt, -, -⟩ := prefixOf_spec s at_ (named s hf)
  generalize hTdef : named s hf = T at himp hret hTmem hPt ⊢
  generalize htidef : (taskIndex s.tasks hf.task).1 = ti at hti hTid ⊢
  have hTti : s.tasks.getD ti default = T := by rw [← hTdef, ← htidef]
  let P := prefixOf s at_ T
  let why := headFailedWords s.issue T.id hf.head hf.kind
  let target := (returnPlace T 0).1
  let T1 : Task := { T with «at» := target, state := TaskRunning, wait := "", pass := T.pass + 1, passedHead := "" }
  let ct := countRound P.s T1 (ownPull T) T.«at»
  obtain ⟨hcid, hcat, -, -, hcline⟩ := countRound_key P.s T1 (ownPull T) T.«at»
  have hq : Quiet ct.2 := countRound_tells P.s T1 (ownPull T) T.«at»
  let E := enter { P with s.tasks := putTask P.s.tasks ti ct.1 } ct.1 true default why default
  let L := Id.run (forIn ct.2 E fun e r => pure (ForInStep.yield (emit r e).2))
  let R := endFailedRun L (openRunOf s T) target
  have hout : branches s at_ hf = (R.s, R.effects) := by
    unfold branches
    simp only [hTti, htidef, himp, ↓reduceIte]
    rfl
  rw [hout]
  have hs : stepAt ct.1 ct.1.«at» = stepAt T target := by
    rw [hcat, stepAt_congr hcline]; exact stepAt_congr rfl _
  obtain ⟨ha, hr, hm⟩ := target_phases T (hsteps T hTmem) (hN T hTmem) hret
  have hkk : (taskIndex P.s.tasks ct.1.id).1 = ti := by
    rw [hPt, hcid]; show (taskIndex s.tasks T.id).1 = ti; rw [← hTti, hTid, htidef]
  obtain ⟨-, hkey, -, -, -⟩ := enterTail_spec P ti ct.1 ct.2 default why default hkk (by rw [hPt]; exact hti)
    (by rw [hPt, hcid, hTti]) (by rw [hs]; exact ha) (by rw [hs]; exact hr) (by rw [hs]; exact hm) hq
  obtain ⟨hEt, -, -⟩ := endFailedRun_spec L (openRunOf s T) target
  have hk : key (R.s.tasks.getD ti default) = key ct.1 := by rw [hEt]; exact hkey
  simp only [key, Prod.mk.injEq] at hk
  exact ⟨hk.1.trans hcid, hk.2.2.2.2.trans hcline⟩

/-- info: 'Workflow.Rows.SettleWake.impl_id_line' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms impl_id_line

/-- After a current `head_failed` of a task that implements, the task the core's state holds under its id
stands at its first implementation step, a step neither the acceptance, the retro nor the merge. -/
theorem impl_after (s : State) (at_ : Core.Time) (r : Read) (hc : PlanContract s) (h : CIFailure s r) :
    stepAt (taskAfter (coreOf s at_ r).1 r.prTask) (taskAfter (coreOf s at_ r).1 r.prTask).«at» =
      stepAt (named s (failedOf r)) (returnPlace (named s (failedOf r)) 0).1 ∧
    (stepAt (named s (failedOf r)) (returnPlace (named s (failedOf r)) 0).1).1.phase ≠ Accepting := by
  obtain ⟨hraise, hcur, himp⟩ := h
  have hcore : coreOf s at_ r = headFailed s at_ (failedOf r) := by simp [coreOf, hraise, step_headFailed]
  have hw := head_failed_whole s at_ (failedOf r) hc
  simp only [step_headFailed] at hw
  obtain ⟨hlen, hat, -, -, -, -, -, -, -, -, -, hfr⟩ := ((hw.2 hcur).2.1 himp)
  obtain ⟨hid, hline⟩ := impl_id_line s at_ (failedOf r) hc hcur himp
  obtain ⟨hti, hTid⟩ := taskIndex_mem hcur.1
  have hids : (headFailed s at_ (failedOf r)).1.tasks.map (·.id) = s.tasks.map (·.id) := by
    refine ids_of_getD hlen fun j hj => ?_
    by_cases hj' : j = (taskIndex s.tasks (failedOf r).task).1
    · subst hj'; exact hid
    · rw [hfr j hj']
  have hU : taskAfter (coreOf s at_ r).1 r.prTask =
      (headFailed s at_ (failedOf r)).1.tasks.getD (taskIndex s.tasks (failedOf r).task).1 default := by
    unfold taskAfter
    rw [hcore, taskIndex_of_ids _ hids]
    rfl
  obtain ⟨⟨-, hsteps, hN⟩, hfirst⟩ := hc
  have hTmem : named s (failedOf r) ∈ s.tasks := getD_mem hti
  have hret := returnsToStep_of_contract _ (hsteps _ hTmem) (hfirst _ hTmem) himp (hN _ hTmem) hcur.2.2.2.2.2
  refine ⟨?_, (target_phases _ (hsteps _ hTmem) (hN _ hTmem) hret).1⟩
  rw [hU, hat, stepAt_congr hline]

/-- info: 'Workflow.Rows.SettleWake.impl_after' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms impl_after

/-! ## The rule's wake wakes nobody for a task that implements -/

theorem wakeOver_nil (r : Read) (queued : List String) (skip : String → Bool) (held : Bool) :
    wakeOver r queued skip [] held = [] := by
  unfold wakeOver settlementWakeRoles
  split
  · rfl
  · split <;> simp [rolesLoop, pairs, wakeLoop]

/-- info: 'Workflow.Rows.SettleWake.wakeOver_nil' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wakeOver_nil

theorem wakeOver_one (r : Read) (queued : List String) (skip : String → Bool) (held : Bool) (st : RunningStep)
    (hph : st.phase ≠ Accepting) (hs : skip (r.worker st.role st.task) = true) :
    wakeOver r queued skip [st] held = [] := by
  have hph' : (st.phase == Accepting) = false := by simpa using hph
  unfold wakeOver settlementWakeRoles
  split
  · rfl
  · split
    · simp [pairs, wakeLoop]
    · cases hst : st.held
      · by_cases hw : stepTakesWork st = true
        · simp [rolesLoop, hst, hph', hw, pairs, tasksOfRole, wakeLoop, hs]
        · simp [rolesLoop, hst, hph', hw, pairs, wakeLoop]
      · simp [rolesLoop, hst, pairs, wakeLoop]

/-- info: 'Workflow.Rows.SettleWake.wakeOver_one' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wakeOver_one

/-- For a CI failure at the current head of a task that implements, whose record agrees with the core, the
rule's wake wakes nobody: the one step it reads after `head_failed` is the task's first implementation step,
whose claim the core owes a start for. -/
theorem after_wakes_nobody (s : State) (at_ : Core.Time) (r : Read) (hc : PlanContract s) (h : CIFailure s r)
    (hag : Agrees r (coreOf s at_ r).1) :
    (compose ruleWake s at_ r).wakes = [] := by
  obtain ⟨hstep, hph⟩ := impl_after s at_ r hc h
  have howed := ((owed_of_failure s at_ r hc h).1 (returnClaim s r)).mpr rfl
  have hsel : selects r = true := by
    have := h.1
    simp only [raises, Bool.and_eq_true] at this
    exact this.1.2
  unfold Agrees at hag
  rw [hstep] at hag
  simp only [compose, ruleWake, readAfter, hsel, ↓reduceIte, stepsOfCore]
  split
  · apply wakeOver_one
    · show (stepAt _ _).1.phase ≠ Accepting
      rw [hstep]; exact hph
    · show (owedBy (coreOf s at_ r)).contains (r.worker (stepAt _ _).1.role r.prTask) = true
      rw [hstep, hag]
      exact List.contains_iff_mem.mpr (List.mem_append_left _ howed)
  · exact wakeOver_nil _ _ _ _

/-- info: 'Workflow.Rows.SettleWake.after_wakes_nobody' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms after_wakes_nobody

/-! ## Every clause but `CarriesRule` -/

theorem settle_wake_clauses : Clauses ruleWake := by
  refine ⟨fun s at_ r => ?_, unchanged_wakes_as_today, fun s at_ r hc h hag => ?_⟩
  · simp only [compose]
    rw [ruleWake_filter]
    refine ⟨fun w hw => ?_, rfl⟩
    have := (List.mem_filter.mp hw).2
    simpa using this
  · obtain ⟨hiff, hcore⟩ := owed_of_failure s at_ r hc h
    have hnone := after_wakes_nobody s at_ r hc h hag
    refine ⟨hiff, hcore, ?_, ?_, hnone⟩
    · simp only [startsOf, hnone, wakesOf, List.countP_nil, Nat.add_zero]
      exact hcore
    · rw [hnone]; simp

/-- info: 'Workflow.Rows.SettleWake.settle_wake_clauses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_wake_clauses

/-! ## Reachable runs -/

/-- Task `a` implements and stands at its implementation step, its run open; its pull request's head is `a1`. -/
def atImplementation : State :=
  Fixtures.issue [{ (Fixtures.task "a" [Fixtures.implementer, Fixtures.tester] 1) with
    pullState := PullRequestOpen, pullHead := "a1" }] [Fixtures.run "a" 1 Implementer 1]

/-- The same task standing at its tester, its implementation passed at `a1`. -/
def atTester : State :=
  Fixtures.issue [{ (Fixtures.task "a" [Fixtures.implementer, Fixtures.tester] 2) with
    pullState := PullRequestOpen, pullHead := "a1", passedHead := "a1" }]
    [Fixtures.run "a" 1 Implementer 1, Fixtures.run "a" 2 Tester 1]

def implStep : RunningStep := { task := "a", role := Implementer, phase := Implementing, held := false }
def testStep : RunningStep := { task := "a", role := Tester, phase := Testing, held := false }

/-- The settlement of `head` of task `a`'s pull request, which the record takes, its check `lint` failing,
with `steps` the task's running steps before it applies; every claim of the issue is released at
generation 3, the outbox holds no start, and `wakeReleased`'s other gates take each claim. -/
def settledAt (head : String) (steps : List RunningStep) : Read :=
  { head, failing := ["lint"], cancelled := [], takes := true, prTask := "a", planned := true, selected := true,
    awaitingChildren := false, issueHeld := false, taskHeld := false, inWorkflow := true, generation := 3,
    running := steps, taskRunning := steps, worker := fun role _ => "LEG-7/" ++ role,
    claim := fun _ => some { released := true, serving := 3 }, queued := [], admits := fun _ => true }

def implClaim : String := "LEG-7/implementer"
def testClaim : String := "LEG-7/tester"

theorem atImplementation_contract : PlanContract atImplementation := by
  unfold PlanContract Contract ImplementsAtSteps; decide

/-- info: 'Workflow.Rows.SettleWake.atImplementation_contract' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms atImplementation_contract

theorem atTester_contract : PlanContract atTester := by
  unfold PlanContract Contract ImplementsAtSteps; decide

/-- info: 'Workflow.Rows.SettleWake.atTester_contract' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms atTester_contract

/-- Reachable, at the state of today's double start: the core owes the implementer's claim and ends its run;
wake.go's loop run after the apply reads the implementer's step and wakes it, since `StartQueued` does not count
the core's phase start; the rule's wake skips the owed claim and wakes nobody, so the claim is started once, by
the core. -/
theorem implementing_starts_once :
    CIFailure atImplementation (settledAt "a1" [implStep]) ∧
      Agrees (settledAt "a1" [implStep]) (coreOf atImplementation 200 (settledAt "a1" [implStep])).1 ∧
      owedClaims (coreOf atImplementation 200 (settledAt "a1" [implStep])).2 = [implClaim] ∧
      endedClaims (coreOf atImplementation 200 (settledAt "a1" [implStep])).2 = [implClaim] ∧
      readAfter (settledAt "a1" [implStep]) (coreOf atImplementation 200 (settledAt "a1" [implStep])).1 =
        ([implStep], false) ∧
      loopAfter (settledAt "a1" [implStep]) (coreOf atImplementation 200 (settledAt "a1" [implStep])) =
        [{ claim := implClaim, role := Implementer, task := "a", checks := ["lint"] }] ∧
      (compose ruleWake atImplementation 200 (settledAt "a1" [implStep])).wakes = [] ∧
      startsOf implClaim (compose ruleWake atImplementation 200 (settledAt "a1" [implStep])) = 1 := by
  decide

/-- info: 'Workflow.Rows.SettleWake.implementing_starts_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms implementing_starts_once

/-- Reachable: the task stands at its tester. The core returns it, ends the tester's run and owes the
implementer's claim; the rule's wake, reading the steps after, wakes neither. -/
theorem tester_run_ended :
    CIFailure atTester (settledAt "a1" [testStep]) ∧
      endedClaims (coreOf atTester 200 (settledAt "a1" [testStep])).2 = [testClaim] ∧
      owedClaims (coreOf atTester 200 (settledAt "a1" [testStep])).2 = [implClaim] ∧
      (compose ruleWake atTester 200 (settledAt "a1" [testStep])).wakes = [] ∧
      startsOf implClaim (compose ruleWake atTester 200 (settledAt "a1" [testStep])) = 1 := by
  decide

/-- info: 'Workflow.Rows.SettleWake.tester_run_ended' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tester_run_ended

/-- The settlement of `a1` with no failing check: a re-run of `lint` that passed. -/
def passedAt (steps : List RunningStep) : Read := { settledAt "a1" steps with failing := [] }

/-- Reachable: a settlement with no failing check raises no `head_failed`, so the core changes nothing; the
core's state owes nothing, and the rule's wake is today's, waking the released implementer. -/
theorem passing_as_today :
    coreOf atImplementation 200 (passedAt [implStep]) = (atImplementation, []) ∧
      readAfter (passedAt [implStep]) atImplementation = readBefore (passedAt [implStep]) ∧
      stateOwed atImplementation = [] ∧
      (compose ruleWake atImplementation 200 (passedAt [implStep])).wakes =
        [{ claim := implClaim, role := Implementer, task := "a", checks := [] }] := by
  decide

/-- info: 'Workflow.Rows.SettleWake.passing_as_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passing_as_today

/-- The core's state after the first red settlement: the implementer's start owed, not yet delivered (its start
may wait for an admission slot). -/
def returned : State := (coreOf atImplementation 200 (settledAt "a1" [implStep])).1

/-- Reachable, the core's own step from `atImplementation`: a later settlement that raises nothing (here the
re-run of `lint` passed) finds the implementer's claim still owed in the core's state. Today's wake would start
it a second time; the rule's wake wakes nobody. -/
theorem later_settlement_wakes_nobody :
    coreOf returned 300 (passedAt [implStep]) = (returned, []) ∧
      stateOwed returned = [implClaim] ∧
      readAfter (passedAt [implStep]) returned = readBefore (passedAt [implStep]) ∧
      todayWake (passedAt [implStep]) (returned, []) =
        [{ claim := implClaim, role := Implementer, task := "a", checks := [] }] ∧
      (compose ruleWake returned 300 (passedAt [implStep])).wakes = [] := by
  decide

/-- info: 'Workflow.Rows.SettleWake.later_settlement_wakes_nobody' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms later_settlement_wakes_nobody

def mergerStep : LineStep := Fixtures.lineStep Merging Merger false false ""
def mergeStep : RunningStep := { task := "a", role := Merger, phase := Merging, held := false }
def mergerClaim : String := "LEG-7/merger"

/-- Tasks `a` and `b` stand at their merges on one merger claim: `a`'s merger released while CI runs on `a1`,
and `b`'s merger start owed. -/
def atMerges : State :=
  { (Fixtures.issue
      [{ (Fixtures.task "a" [Fixtures.implementer, mergerStep] 2) with
          pullState := PullRequestOpen, pullHead := "a1", passedHead := "a1" },
       Fixtures.task "b" [Fixtures.implementer, mergerStep] 2]
      [Fixtures.run "a" 1 Implementer 1, Fixtures.run "a" 2 Merger 1, Fixtures.run "b" 2 Merger 2]) with
    owed := [{ effect := 5, claim := mergerClaim, task := "b", place := 2, role := Merger, entry := 2 }],
    lastEffect := 5 }

theorem atMerges_contract : PlanContract atMerges := by
  unfold PlanContract Contract ImplementsAtSteps; decide

/-- info: 'Workflow.Rows.SettleWake.atMerges_contract' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms atMerges_contract

/-- Reachable: a CI check fails at `a1` while `a` stands at its merge. The core carries the failure to `a`'s
work (the implementer's start) and ends the merger's run; today's wake wakes the merger, and the rule's wake
wakes nobody. -/
theorem merger_not_woken :
    CIFailure atMerges (settledAt "a1" [mergeStep]) ∧
      endedClaims (coreOf atMerges 200 (settledAt "a1" [mergeStep])).2 = [mergerClaim] ∧
      owedClaims (coreOf atMerges 200 (settledAt "a1" [mergeStep])).2 = [implClaim] ∧
      todayWake (settledAt "a1" [mergeStep]) (atMerges, []) =
        [{ claim := mergerClaim, role := Merger, task := "a", checks := ["lint"] }] ∧
      (compose ruleWake atMerges 200 (settledAt "a1" [mergeStep])).wakes = [] := by
  decide

/-- info: 'Workflow.Rows.SettleWake.merger_not_woken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_not_woken

end Workflow.Rows.SettleWake
