import Cores.Workflow.Fact
import Cores.Workflow.StagedLinger
import Cores.Workflow.Faults.HoldLinger
import Lean.Elab.Command
import Lean.Util.CollectAxioms

/-!
Isolated extraction of the staged progress source.
`Fact` imports the real `Step`; neither is copied or replaced. The executable sources
refuse and spend the report (`core/workflow/step.go:213–215`). The earlier root-leave
transaction, not the report, has already closed the planner run. The loaded state keeps
the saved entry but contains no open run or owed start for it.

This checks the original staged predicates against that runtime, not the cut's stale proof modules.
In `f779c6fe`, `Progress.lean:402–404` still refers to removed `State.resting`, `TaskHeld`,
`TaskHeldForChildren`, and `AgentOccupant.childrenHeld`. That exact cut predicate cannot elaborate
against the cut runtime. The staged source has its own `NoHolds` and includes `NextMove.children`.
Line references on the extractions below are to the staged source.
-/

namespace Workflow
namespace Rows

-- Rows/Inputs.lean:22–24,258–259.
def ImplementsAtSteps (u : Task) : Prop :=
  ∀ step ∈ u.line, step.implements = true →
    step.phase ≠ Accepting ∧ step.phase ≠ Retro ∧ step.phase ≠ Merging

def Contract (s : State) : Prop :=
  (s.tasks.map (·.id)).Nodup ∧ (∀ u ∈ s.tasks, ImplementsAtSteps u) ∧ (∀ u ∈ s.tasks, u.line.length < 2 ^ 62)

end Rows
namespace Progress

-- Progress.lean:61,69–80,87–89,97–109,115–135,165–200,206–238,243–255,258–315.
def OpenTask (s : State) (t : Task) : Prop := t ∈ s.tasks ∧ Finished t = false

def WaitsAfterReport (t : Task) : Prop :=
  phaseAt t = Reviewing ∨ phaseAt t = Implementing ∨ phaseAt t = Merging

def ReportOwed (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation ∧
    ((rowAt s.rows t.id t.«at» r.role).completed = 0 ∨ ¬ WaitsAfterReport t)

def ReportTaken (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation ∧
    (rowAt s.rows t.id t.«at» r.role).completed ≠ 0 ∧ WaitsAfterReport t

def heldIdentity (s : State) (i : Nat) : AgentIdentity :=
  let w := s.agentWaiters.getD i default
  let t := s.tasks.getD (taskIndex s.tasks w.task).1 default
  if (stepAt t w.place).2 then startIdentity s t (stepAt t w.place).1 w.claim
  else { planned := w.agent, claim := w.claimAgent }

def HeldStart (s : State) (t : Task) (i : Nat) : Prop :=
  i < s.agentWaiters.length ∧ (s.agentWaiters.getD i default).task = t.id ∧
    (s.agentWaiters.getD i default).place = t.«at» ∧ (s.agentWaiters.getD i default).generation = s.generation ∧
    (s.agentWaiters.getD i default).episode ≠ 0 ∧ invalidAgentWait s (s.agentWaiters.getD i default) = ""

def OccupantHolds (s : State) (i : Nat) (a : AgentOccupant) : Prop :=
  a ∈ s.runningAgents ∧ a.task ≠ (s.agentWaiters.getD i default).task ∧
    agentsMatch (heldIdentity s i) { planned := a.agent, claim := a.claimAgent } = true

def EarlierHolds (s : State) (i j : Nat) : Prop :=
  j < i ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    invalidAgentWait s (s.agentWaiters.getD j default) = "" ∧
    (taskIndex s.tasks (s.agentWaiters.getD j default).task).2 = true ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).state = TaskRunning ∧
    agentsMatch (heldIdentity s i)
      { planned := (s.agentWaiters.getD j default).agent, claim := (s.agentWaiters.getD j default).claimAgent } = true

def Blocked (s : State) (i : Nat) : Prop := (∃ a, OccupantHolds s i a) ∨ ∃ j, EarlierHolds s i j

def attesterInputs (s : State) (u : Task) : List String :=
  if implements u then [u.id] else implementationInputs s.tasks u

inductive AttestReach (s : State) (a : String) : String → Prop
  | self : AttestReach s a a
  | via {v : Task} {x y : String} : v ∈ s.tasks → v.line.any (fun step => step.attests) = true →
      attesterCovered s v = true → AttestReach s a y → y ∈ attesterInputs s v → x ∈ attesterInputs s v →
      AttestReach s a x

inductive WaitsFor (s : State) (t : Task) : Task → Prop
  | input {u : Task} : u ∈ s.tasks → u.id ∈ t.needs ++ implementationInputs s.tasks t →
      (stepsPassed u = false ∨ u.passedHead = "") → Finished u = false → WaitsFor s t u
  | need {u : Task} : u ∈ s.tasks → u.id ∈ t.needs → Finished u = false → WaitsFor s t u
  | gate {u : Task} : merges t = true → t.wait = WaitAttestation → u ∈ s.tasks → u.id ≠ t.id → Finished u = false →
      WaitsFor s t u
  | attester {u : Task} {x : String} : u ∈ s.tasks → u.id ≠ t.id → u.line.any (fun step => step.attests) = true →
      AttestReach s t.id x → x ∈ attesterInputs s u → attesterCovered s u = false → Finished u = false →
      WaitsFor s t u
  | throughFinished {u w : Task} {x : String} : u ∈ s.tasks → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → AttestReach s t.id x → x ∈ attesterInputs s u →
      attesterCovered s u = false → Finished u = true →
      w ∈ s.tasks → w.id ∈ attesterInputs s u → w.id ≠ u.id → stepsPassed w = false → Finished w = false →
      WaitsFor s t w

def NoticePullRequestClosed : String := "pr-closed-unmerged"

inductive NoticeOwed (s : State) (t : Task) : Notice → Prop
  | acceptance : Idle t → phaseAt t = Accepting →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  | pullRequestElsewhere : Idle t → phaseAt t = Implementing → ReportTaken s t →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestMissing, task := t.id, place := t.«at» }
  | mergedIntoIssueBase : Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  | closeHeld : Idle t → phaseAt t = Merging → onMainByOwnPullRequest t = true → s.closeHeld = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  | pullRequestClosed : Idle t → phaseAt t = Merging → t.pullState = PullRequestClosed →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestClosed, task := t.id, place := t.«at» }

def MergeQueued (_s : State) (t : Task) : Prop :=
  Idle t ∧ phaseAt t = Merging ∧ t.pullState = PullRequestOpen

def ChildrenDependency (s : State) (t : Task) : Prop :=
  t.state = TaskAwaitingChildren ∧ s.childrenWait.owner = t.id ∧
    s.childrenWait.start = phaseAt t ∧ s.childrenWait.start ≠ "" ∧
    s.childrenWait.children ≠ [] ∧ s.explicitPlan = false

inductive NextMove (reaches : Notice → Prop) (s : State) : Task → Prop
  | owed {t : Task} : Idle t → StartOwed s t → NextMove reaches s t
  | held {t : Task} (i : Nat) : t.state = TaskRunning → t.wait = WaitAgent → HeldStart s t i → Blocked s i →
      (∀ a, OccupantHolds s i a → ∃ u ∈ s.tasks, u.id = a.task) →
      (∀ a, OccupantHolds s i a → ∀ u ∈ s.tasks, u.id = a.task → NextMove reaches s u) →
      (∀ j, EarlierHolds s i j → ∀ u ∈ s.tasks, u.id = (s.agentWaiters.getD j default).task → NextMove reaches s u) →
      NextMove reaches s t
  | report {t : Task} : Idle t → ReportOwed s t → NextMove reaches s t
  | read {t : Task} : Attesting t → ReadDue s t → NextMove reaches s t
  | join {t : Task} : t.state = TaskRunning → t.wait = WaitJoin → NextMove reaches s t
  | waitsOn {t u : Task} : Attesting t → WaitsFor s t u → NextMove reaches s u → NextMove reaches s t
  | needsWait {t u : Task} : Unstarted t → u ∈ s.tasks → u.id ∈ t.needs → ¬ NeedDone s u → NextMove reaches s u →
      NextMove reaches s t
  | notice {t : Task} (n : Notice) : NoticeOwed s t n → reaches n → NextMove reaches s t
  | mergeQueued {t : Task} : MergeQueued s t → NextMove reaches s t
  | startReady {t : Task} : s.lingers = false → Unstarted t → (∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      NextMove reaches s t
  | heldByVerifying {t : Task} : t.wait = WaitVerifying → (∃ u ∈ s.tasks, u.state = TaskVerifying) →
      NextMove reaches s t
  | children {t : Task} : ChildrenDependency s t → NextMove reaches s t

def Progressing (reaches : Notice → Prop) (s : State) : Prop :=
  s.outOfWorkflow = false → ∀ t, OpenTask s t → NextMove reaches s t

-- Progress.lean:322–330,348–369,413–421,439–464,558–579,595–635.
def NeedsAcyclic (s : State) : Prop :=
  ∃ rank : String → Nat, ∀ t ∈ s.tasks, ∀ n ∈ t.needs, rank n < rank t.id

def OneMerge (s : State) : Prop :=
  (∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges t = true → merges u = true → t.id = u.id) ∧
    ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges u = true → u.id ∉ t.needs

def EntriesBelow (s : State) : Prop :=
  (∀ r ∈ s.openRuns, 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role)) ∧
    ∀ o ∈ s.owed, o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role)

def RunsApart (s : State) : Prop :=
  ∀ r ∈ s.openRuns, ∀ u ∈ s.runs, r.task = u.task → r.role = u.role → r.entry = u.entry → 0 < r.entry →
    r.place = u.place ∧ r.generation = s.generation

def NoMergeWaits (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.start.phase ≠ Merging

instance (s : State) : Decidable (NoMergeWaits s) := by unfold NoMergeWaits; infer_instance

def NoHolds (s : State) : Prop :=
  s.lingers = false ∧ s.beneath = [] ∧ s.openChildren = [] ∧
    ∀ t ∈ s.tasks, t.state ≠ TaskStopped ∧ t.state ≠ TaskAwaitingChildren

theorem NoHolds.not_staged {s : State} (h : NoHolds s) : ¬ StagedLinger s :=
  fun hs => by
    change s.lingers = true at hs
    rw [h.1] at hs
    contradiction

def IdleCarried (s : State) (t : Task) : Prop :=
  StartOwed s t ∨ OpenRunAt s t ∨ phaseAt t = Accepting ∨
    (phaseAt t = Merging ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true) ∨
    (phaseAt t = Merging ∧ (t.pullState = PullRequestOpen ∨ t.pullState = PullRequestClosed ∨
      onMainByOwnPullRequest t = true ∧ s.closeHeld = true)) ∨
    t.«at» = 0

def Carried (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation) ∨
      (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ t.wait = WaitVerifying) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation ∨ t.wait = WaitVerifying → s.attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation ∨ t.state = TaskRunning ∧ t.wait = WaitVerifying → implements t = true →
      merges t = true) ∧
    (Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
    (Idle t → IdleCarried s t) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i)

def Ledger (P : List (String × Int64)) (s : State) : Prop :=
  ∀ t ∈ s.tasks, (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
    ((t.id, t.«at») ∉ P → Carried s t)

def Occupants (s : State) : Prop :=
  s.runningAgents.Pairwise (fun a b => a.task < b.task ∨ a.task = b.task ∧ a.place < b.place) ∧
  ∀ a ∈ s.runningAgents,
    ∃ t ∈ s.tasks, t.id = a.task ∧
      (Idle t ∧ (stepAt t t.«at»).2 = true ∨ t.state = TaskRunning ∧ t.wait = WaitJoin)

def StartMatches (s : State) (start : Owe) : Prop :=
  start.phase ≠ Merging ∧
  ∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place →
    t.state = TaskRunning ∧ (t.wait = "" ∨ t.wait = WaitAgent) ∧
    (stepAt t start.place).2 = true ∧ (stepAt t start.place).1.role = start.role ∧
      (stepAt t start.place).1.phase = start.phase ∧ claimOf s t start.place = start.claim

def RefusedStart (s : State) (o : Owed) : Prop :=
  o.entry ≠ 0 ∧ (∃ t ∈ s.tasks, t.id = o.task ∧ t.«at» = o.place) ∧
    ∀ r ∈ s.runs, ¬ (r.task = o.task ∧ r.place = o.place ∧ r.entry = o.entry)

instance (s : State) (o : Owed) : Decidable (RefusedStart s o) := by unfold RefusedStart; infer_instance

def EventOK (s : State) (e : Event) : Prop :=
  (e.kind = EventAwaitAgent → StartMatches s e.agentStart) ∧
  (e.kind = EventDelivered → ∀ o ∈ s.owed, o.effect = e.effect →
    ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∧
  (e.kind = EventReport → ∀ o ∈ s.owed, o.role = e.report.role →
    (∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∨ RefusedStart s o) ∧
  (e.kind = EventReport → (e.report.role = Tester ∨ isLegionRole e.report.role = false) →
    e.report.verdict = VerdictPass ∨ e.report.verdict = VerdictFail) ∧
  (e.kind = EventPullRequest → e.pullRequest.own = true →
    e.pullRequest.pullRequest.state = s.pullRequest.state ∧
      e.pullRequest.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase)

-- ProgressWrites.lean:774–775.
namespace Writes

def ReadmitStalls (s' : State) : Prop :=
  ∃ t ∈ s'.tasks, Idle t ∧ (stepAt t t.«at»).2 = true ∧ ¬ IdleCarried s' t

end Writes

-- ProgressPassHead.lean:48–49; ProgressKept.lean:25–30.
def PassReadHead (s : State) : Prop :=
  ∀ a ∈ s.evidence, a.verdict = VerdictPass → a.readHead ≠ ""

structure Kept (s : State) : Prop where
  passReadHead : PassReadHead s

theorem kept_empty {s : State} (h : s.evidence = []) : Kept s :=
  ⟨fun a ha => by rw [h] at ha; cases ha⟩

-- ProgressStated.lean:45–86,205–219.
def ContractL (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ EntriesBelow s ∧ (RunsApart s ∧ NoMergeWaits s) ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

def LingerLoadClosed (s : State) : Prop :=
  s.lingers = true → ∀ r ∈ s.openRuns, runOver s r none = false

def InvL (s : State) : Prop :=
  ContractL s ∧ LingerLoadClosed s ∧
    (NoHolds s → Occupants s ∧ (¬ Writes.ReadmitStalls s → Ledger [] s))

def ActsL (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      ActsL stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ ContractL s' ∧ (NoHolds s' → Occupants s') ∧
      ActsL stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

def CloseOKL (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) (s : State) :
    Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    ActsL stepFn CloseAct
      (fun x => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsL stepFn AvailAct (fun _ => HandOrder «at» mid)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 [] post)
      (stepFn s (NewSettle «at»)).1 [] mid

def FactActsL (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsL stepFn (fun _ _ => True) (CloseOKL stepFn «at» mid post)

def FactsOKL (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActsL stepFn «at» mid post s [] acts ∧ FactsOKL stepFn (factOf stepFn s acts «at» mid post) facts

def FactKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act),
    InvL s → Kept s → FactActsL stepFn «at» mid post s [] acts →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at» mid post) t n → reaches n) →
    InvL (factOf stepFn s acts «at» mid post) ∧ Kept (factOf stepFn s acts «at» mid post) ∧
      Progressing reaches (factOf stepFn s acts «at» mid post)

def RunKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time × List Act × List Act)), InvL s →
    Kept s → FactsOKL stepFn s facts → ∀ k, 0 < k → k ≤ facts.length →
      (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
      Progressing reaches (runFacts stepFn s (facts.take k))

namespace Holds

-- ProgressHolds.lean:23–31,40,48–49 (the instances used by the witness).
instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance
instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance

macro "contractL_dec" : tactic =>
  `(tactic| (unfold ContractL; refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> decide +kernel))

-- ProgressHolds.lean:88–122,150–155.
theorem idle_no_move {reaches : Notice → Prop} {s : State} {t : Task} (hI : Idle t) (h0 : t.«at» ≠ 0)
    (hO : ¬ StartOwed s t) (hR : ¬ OpenRunAt s t) (hAcc : phaseAt t ≠ Accepting) (hM : phaseAt t ≠ Merging) :
    ¬ NextMove reaches s t := by
  have hw : t.wait = "" := hI.2
  have hs : t.state = TaskRunning := hI.1
  intro h
  cases h with
  | owed _ ho => exact hO ho
  | held _ _ hw' _ _ _ _ => rw [hw] at hw'; exact absurd hw' (by decide)
  | report _ hr =>
    obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
    exact hR ⟨r, hr, h1, h2, h3⟩
  | read ha _ =>
    rcases ha with ha | ha
    · rw [hs] at ha; exact absurd ha (by decide)
    · rw [hw] at ha; exact absurd ha.2 (by decide)
  | join _ hw' => rw [hw] at hw'; exact absurd hw' (by decide)
  | waitsOn ha _ _ =>
    rcases ha with ha | ha
    · rw [hs] at ha; exact absurd ha (by decide)
    · rw [hw] at ha; exact absurd ha.2 (by decide)
  | notice _ hn _ =>
    cases hn with
    | acceptance _ hp => exact hAcc hp
    | pullRequestElsewhere _ _ hr =>
      obtain ⟨r, hr, h1, h2, h3, _⟩ := hr
      exact hR ⟨r, hr, h1, h2, h3⟩
    | mergedIntoIssueBase _ hp _ _ => exact hM hp
    | closeHeld _ hp _ _ => exact hM hp
    | pullRequestClosed _ hp _ => exact hM hp
  | mergeQueued hm => exact hM hm.2.1
  | needsWait hu _ _ _ _ => exact h0 hu.2.2
  | startReady _ hu _ => exact h0 hu.2.2
  | heldByVerifying hv _ => rw [hw] at hv; exact absurd hv (by decide)
  | children hc => exact absurd (hs.symm.trans hc.1) (by decide)

def onlyTask (s : State) : Task := s.tasks.getD 0 default

theorem not_progressing {reaches : Notice → Prop} {s : State} (hout : s.outOfWorkflow = false)
    (ho : OpenTask s (onlyTask s)) (h : ¬ NextMove reaches s (onlyTask s)) : ¬ Progressing reaches s :=
  fun hp => h (hp hout _ ho)

-- ProgressHolds.lean:168–200 (only the staged planner fixture).
def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p" }

def implementStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def planning (next : LineStep) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
    tasks := [{ (default : Task) with id := "a", line := [planStep, next], «at» := 1, state := TaskRunning }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Planner, claim := "p", entry := 1, given := true }],
    owed := [{ effect := 1, claim := "p", task := "a", place := 1, role := Planner, entry := 1 }],
    lastEffect := 2, runningAgentsKnown := true,
    runningAgents := [{ task := "a", place := 1, agent := "", claimAgent := "p" }],
    openRuns := [{ generation := 3, task := "a", place := 1, role := Planner, claim := "p", entry := 1,
                   retroOpen := false }] }

def planned : Report :=
  { (default : Report) with
    key := "planner-1", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h1", body := "{}", record := "rec", version := 1, session := "s" }

def plannedFact : List Act := [.event (NewReport 200 planned)]

def lingering : State :=
  { planning implementStep with lingers := true, openRuns := [], owed := [], runningAgents := [] }

-- ProgressHolds.lean:609–617,648–657.
theorem staged_linger_stalls :
    InvL lingering ∧ Kept lingering ∧ FactActsL step 300 [] [] lingering [] plannedFact ∧
    StagedLinger lingering ∧ ∀ reaches, ¬ Progressing reaches (factOf step lingering plannedFact 300 [] []) := by
  refine ⟨⟨by contractL_dec, by unfold LingerLoadClosed lingering; decide +kernel,
    fun h => (NoHolds.not_staged h rfl).elim⟩, kept_empty rfl, ?_, rfl, fun reaches => ?_⟩
  · simp only [plannedFact, FactActsL, ActsL, CloseOKL]
    decide +kernel
  · exact not_progressing (by decide +kernel) (by decide +kernel)
      (idle_no_move (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
        (by decide +kernel) (by decide +kernel))

theorem holds_refutes : ¬ FactKeepsProgress step := fun h => by
  obtain ⟨hI, hK, hF, -, hP⟩ := staged_linger_stalls
  exact hP (fun _ => True) (h (fun _ => True) _ _ _ _ _ hI hK hF (fun _ _ _ => trivial)).2.2

theorem staged_linger_refutes_run : ¬ RunKeepsProgress step := fun h => by
  obtain ⟨hI, hK, hF, -, hP⟩ := staged_linger_stalls
  have hRun : FactsOKL step lingering [(plannedFact, 300, [], [])] := ⟨hF, trivial⟩
  exact hP (fun _ => True) (h (fun _ => True) lingering [(plannedFact, 300, [], [])] hI hK hRun
    1 (by decide) (by decide) (fun _ _ _ => trivial))

end Holds
end Progress
end Workflow

open Lean in
run_cmd do
  let allowed := #[``propext, ``Classical.choice, ``Quot.sound]
  let planted ← collectAxioms ``sorryAx
  unless planted.contains ``sorryAx && !(planted.all allowed.contains) do
    throwError "axiom collector did not reject its sorryAx control"
  for name in #[``Workflow.Progress.Holds.staged_linger_stalls,
                ``Workflow.Progress.Holds.holds_refutes,
                ``Workflow.Progress.Holds.staged_linger_refutes_run,
                ``Workflow.Faults.HoldLinger.staged_late_report_after_leave] do
    let axioms ← collectAxioms name
    for dependency in axioms do
      unless allowed.contains dependency do
        throwError "{name} depends on unexpected axiom {dependency}"
