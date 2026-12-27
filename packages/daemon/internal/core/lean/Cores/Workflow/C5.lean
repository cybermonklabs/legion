import Cores.Workflow.C5Frames
import Cores.Workflow.S6Judge
import Cores.Workflow.C5Reach
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.PullRequestMergeWitness
import Cores.Workflow.Rows.InputsOf
import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.StartPasses
import Cores.Workflow.AcceptedMark
import Cores.Workflow.SignOffRest
import Cores.Workflow.SettleWaits

/-!
# Contract C5 over the workflow core: an obligation opened once, closed at its outcome, mooted at its withdrawal

The workflow core's part of contract C5, five statements over `Workflow.step`, each for every state
and every event:

- (a) `open_once`: each triggering event emits `Open` once. Every non-resent `owe_task` or
  `owe_entry` effect is followed at once by one `Open` of kind `step` whose subject is the owed run's
  `<issue>/<task>/<place>/<role>/<entry>`, episode the owe effect's id, owner `s.owner` (the issue's
  architect), work limit `DeliverBound`, until 0. Every `await_agent` (a busy agent holds the entry's
  start) is followed at once by one `Open` of kind `start`, subject
  `<issue>/<task>/<place>/<role>/agent-wait`, episode the await's id, work limit `StartBound`. No other
  `Open` is emitted: each `Open` follows its trigger at once. A resent owe does not open another
  obligation. A report the step takes spends its key: `applied` holds it with its body after, which the runner reads
  to answer the same report again with no step (the copy has no rule for a key `applied` holds: `Workflow.report`).
- (a) `refused_again_opens_nothing`: a report the step refuses without spending its key (rules 3, 4,
  7, 8a, 8b, 8c, 14 to 16, a `returnTo` below 0, a merger's report of no run or its receipt's repeat), sent again, opens
  nothing. 8c owes the current entry's task the first time; on a repeat it resends the owe without
  opening another obligation.
- (b) `close_only_at_outcome`: a `Close` of kind `step` is emitted only for an owed task in `s.owed`,
  with outcome `delivered` only on a delivered event naming its effect, and `advanced` only on a taken
  report of that task's run. A `Close` of kind `start` has outcome `started` and names, by episode and
  subject, a start open in the input state or held earlier in the step (`NamesStart`), only at an
  agent-available fact of the state's generation or at that start's work point.
- (c) `moot_only_at_withdrawal`: a `Moot` comes only at a withdrawing event (a report, a pull request
  event, an agent-available fact, a held start's work point, an `AwaitAgent`,
  a `Settle` or a `SettleStart`). A `Moot` of kind `step` names a task owed before the step or
  by an owe effect in it, by `Core.EntrySuperseded` where the step owes the task's place and role again or holds
  its start (`await_agent`), each only where the event enters that task at that place (`MergeEntered`) and that
  role is the role of the input task's step there (`C5Frames.RoleNamed`); asks it to rejoin, only at an event
  that runs the settle pass (`C5Frames.JoinedByEvent`; whom that pass rejoins, the settle statement fixes at a
  `Settle` of a state whose task ids are distinct, and the report statement states at a report); takes its
  merge at a merging step of
  that role, or enters a merge place after the pull request merged into the issue base, each only where the
  event enters that task at that place; or by `Core.RunEnd` where a `Settle` or `SettleStart` ends its run, a
  `stopped` `end_step` of its task, role and entry above 0 (`RunEnded`; by the input rule
  `C5Frames.RunEntryNamesRun` they name that run alone). A `Moot` of kind `start` names an open start
  (`NamesStart`) that the event withdraws (`StartWithdrawn`), by its word: an agent-available fact of the state's
  generation that finds the start stale by that word
  (`staleWait`, the rule `AgentWaitRules` shares with `Proofs.lean`), or a new entry of its task where the event
  enters it (`EnteredAgain`; `NoStop`: no step stops a task), by `RunEnd` where the start is of a prior generation.
- (d) `work_point_closes_nothing`: a work point of any kind but a held start's (a step's delivery) changes
  nothing and emits nothing; the work point of a held start closes only that start, `started`.
- At a run's end: the run-end pass of a `Settle` and of a `SettleStart` (`endOverRuns_pass`) appends only
  step moots by run end and `stopped` `end_step`s, owes nothing, and leaves no task owed for a run it
  ended. A `SettleStart` is that pass alone (`settle_start_only_ends`: it owes, opens and closes nothing;
  `settle_start_leaves_nothing_owed`).
- At an `AwaitAgent`: it opens at most one obligation, a start for the issue's architect with the start
  bound (`await_agent_opens_one_start`); where a valid held start of that task, place and generation
  stands, it changes nothing (`await_agent_held_changes_nothing`).

Each statement is a `def` over a step function, so a planted fault refutes it: `Faults/OpenTwice.lean`,
`Faults/CloseEarly.lean`, `Faults/MootAnyBy.lean`, `Faults/WorkPointCloses.lean`, `Faults/OweAgain.lean`,
`Faults/OpenOnResend.lean`, `Faults/StartPointClosesOther.lean`,
`Faults/StartMootUnwithdrawn.lean`, `Faults/MootUnentered.lean`, `Faults/SettleStartOpens.lean`,
`Faults/RunEndLeavesOwed.lean` and `Faults/AwaitAgentAgain.lean`.

The proof shows that every stepping the step passes through is `Ok`: the issue, its owner, the applied
keys and the generation kept, every owed task owed before the step or by an owe effect of it, every held
start open, and the effects so far `Good`, (a) to (c) on their own. `ok_step` proves a helper keeps `Ok`
by the head of each term of its body; the places a helper withdraws tasks (`enterReady`, a busy entry's
`waitAgent`, `rejoinAttester`) and the one place it rewrites an emitted owe (`returnAttested`) have their own
lemmas. An entry moots its task's held starts before it emits the owe or the `await_agent` that withdraws them:
between the two the stepping is `Pending`, and the block's lemma checks the cause in its tail. The held start's
loops are proved by `forIn_inv`.
-/

namespace Workflow

-- One list of `simp` facts unfolds `report` along every path of a case; each path uses part of it.
set_option linter.unusedSimpArgs false

variable {s : State} {e : Event} {A : List Applied}

/-! ## C5's words -/

/-- The subject of a busy agent's held start (`doc.go`): `<issue>/<task>/<place>/<role>/agent-wait`. -/
def startSubject (issue task : String) (place : Int64) (role : String) : String :=
  s!"{issue}/{task}/{place}/{role}/agent-wait"

/-- The obligation each trigger opens. -/
def expects (s : State) (f : Effect) : Option Core.Open :=
  if (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry) ∧ f.owe.resent = false then
    some { kind := ObligationStep, subject := subjectOf s.issue f.owe.task f.owe.place f.owe.role f.owe.entry,
           episode := f.id, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 }
  else if f.kind = EffectAwaitAgent then
    some { kind := "start", subject := startSubject s.issue f.owe.task f.owe.place f.owe.role, episode := f.id,
           owner := s.owner, workLimit := Core.StartBound, «until» := 0 }
  else none

/-- `o` is owed by an owe effect of `effs`: the effect whose id is `o`'s, owing `o`'s run to `o`'s claim. -/
def OwedBy (effs : List Effect) (o : Owed) : Prop :=
  ∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectOweEntry) ∧ g.owe.resent = false ∧
    g.id = o.effect ∧ g.owe.claim = o.claim ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧
    g.owe.role = o.role ∧ g.owe.entry = o.entry

/-- `w0` and `w` name the same held start: its episode, task, place, role and generation. -/
def SameStart (w0 w : AgentWaiter) : Prop :=
  w0.episode = w.episode ∧ w0.task = w.task ∧ w0.place = w.place ∧ w0.role = w.role ∧ w0.generation = w.generation

/-- `w`'s start is held by an `await_agent` of `effs`, the effect whose id is its episode. -/
def HeldIn (effs : List Effect) (w : AgentWaiter) : Prop :=
  ∃ g ∈ effs, g.kind = EffectAwaitAgent ∧ g.id = w.episode ∧ g.owe.task = w.task ∧ g.owe.place = w.place ∧
    g.owe.role = w.role ∧ g.agentWait.generation = w.generation

/-- `w`'s start is open: held in the input state, or held by an `await_agent` of the step. -/
def StartOpen (s : State) (effs : List Effect) (w : AgentWaiter) : Prop :=
  (∃ w0 ∈ s.agentWaiters, SameStart w0 w) ∨ HeldIn effs w

/-- `f` names the held start `w`, open in the input state or held earlier in the step, by its episode
and its subject. -/
def NamesStart (s : State) (effs : List Effect) (episode : Core.EffectID) (subject : String) (w : AgentWaiter) :
    Prop :=
  w.episode ≠ 0 ∧ (w ∈ s.agentWaiters ∨ HeldIn effs w) ∧ episode = w.episode ∧
    subject = startSubject s.issue w.task w.place w.role

def StepCloseOK (s : State) (e : Event) (f : Effect) : Prop :=
  ∃ o ∈ s.owed,
    f.close = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                episode := o.effect, outcome := f.close.outcome } ∧
    (f.close.outcome = Core.Delivered ∧ e.kind = EventDelivered ∧ o.effect = e.effect ∨
     f.close.outcome = Core.Advanced ∧ e.kind = EventReport ∧ Taken s e.report ∧ runMatch s e.report o = true)

/-- The events at which a held start can end in `started`: an agent-available fact of the state's
generation, or the start's own work point. -/
def StartsAt (s : State) (e : Event) (episode : Core.EffectID) (subject : String) : Prop :=
  e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∧ e.point.episode = episode ∧ e.point.subject = subject

/-- A start ends `started` only as an open start, at an event that can start it. -/
def StartCloseOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  f.close.kind = "start" ∧ f.close.outcome = Core.Started ∧
    ∃ w, NamesStart s effs f.close.episode f.close.subject w ∧ StartsAt s e w.episode f.close.subject

def CloseOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  StepCloseOK s e f ∨ StartCloseOK s e effs f

/-- The step takes the merge of `o`'s task, place and role, and that place is a merging step of that role in the
input. -/
def MergeTakeCause (s : State) (effs : List Effect) (o : Owed) : Prop :=
  (∃ g ∈ effs, g.kind = EffectTakeMerge ∧ g.step.task = o.task ∧ g.step.place = o.place ∧ g.step.role = o.role) ∧
    ∃ t ∈ s.tasks, t.id = o.task ∧ (stepAt t o.place).1.phase = Merging ∧ (stepAt t o.place).1.role = o.role

/-- The pull request the step reads: the event's, at a pull request event of the issue's own pull request; since S3
only where the event's cause is not `review`, at which the core keeps the state's pull request and writes only its
approval, the merger's mark and the reviews it consumed (LEGION's Q5; the restatement INFRA-6532 S3's owner approved on
2026-12-18). -/
def EventPull (s : State) (e : Event) : PullRequest :=
  if e.kind == EventPullRequest && s.ownsPullRequest e.pullRequest.pullRequest && e.pullRequest.cause != CauseReview
    then e.pullRequest.pullRequest else s.pullRequest

/-- The move of `o`'s task into its merge at `o`'s place, whose step is of `o`'s role, finds the task's own pull
request merged into another issue's branch (the input task's `pullState` and `pullMergedIntoIssueBase`, which no step
writes): the move enters the merge with nothing owed. The move reads the moving task's own pull request, never the
event's (`enterReady`, LEGION's decision of 2026-12-18 01:51Z). -/
def MergeBaseCause (s : State) (_e : Event) (o : Owed) : Prop :=
  ∃ t ∈ s.tasks, t.id = o.task ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true ∧
    (stepAt t o.place).1.phase = Merging ∧ (stepAt t o.place).1.role = o.role

/-- The event enters `task` at `place` (`C5Frames.EnteredByEvent`), in a state whose tasks have distinct
ids (`C5Frames.DistinctTasks`, the workflow State's input contract). -/
def MergeEntered (s : State) (e : Event) (task : String) (place : Int64) : Prop :=
  C5Frames.DistinctTasks s → C5Frames.EnteredByEvent s e task place

/-- The step holds `o`'s task for its attestation at `o`'s place, whose step is of `o`'s role: the event would move
that task on from that place (`MergeEntered` at the place after it: a taken report's own task, the task a pull request
event reaches, a task a settle moves on), and the gate holds it there (LEGION, 2026-12-16 17:05Z: the attestation wait
withdraws the starts still owed at the task's place and role, as an entry does before it waits for an agent, since
the wait's release owes a fresh entry). -/
def AttestWaitCause (s : State) (e : Event) (o : Owed) : Prop :=
  MergeEntered s e o.task (o.place + 1) ∧ C5Frames.RoleNamed s o.task o.place o.role

/-- The step moves `o`'s task off `o`'s place: the event enters that task at another place (`C5Frames.EnteredByEvent`),
in a state whose tasks have distinct ids. LEGION's decision of 2026-12-19 04:37:14Z (#10082 design row 3): an owe at a
place is mooted, no longer wanted, in the same step its task leaves that place by any move (a move on, a return to
another place, an input's return), so no obligation outlives its task's standing. -/
def LeaveCause (s : State) (e : Event) (o : Owed) : Prop :=
  C5Frames.DistinctTasks s → ∃ p, p ≠ o.place ∧ C5Frames.EnteredByEvent s e o.task p

/-- `o` is owed for a run a settle ends: an `end_step` of `o`'s task, role and entry, `stopped`, at a `Settle` or
a `SettleStart`, where `o`'s entry is above 0 (`doc.go`, "A Settle at time t": "each task Owed still holds for it
(its Task, Role and Entry, where Entry is above 0) is mooted as run end, then end_step names the run ... with
Result stopped"). Under the input rule `C5Frames.RunEntryNamesRun` that task, role and entry name one run. -/
def RunEnded (e : Event) (effs : List Effect) (o : Owed) : Prop :=
  (e.kind = EventSettle ∨ e.kind = EventSettleStart) ∧ 0 < o.entry ∧
    ∃ g ∈ effs, g.kind = EffectEndStep ∧ g.step.result = ResultStopped ∧ g.step.task = o.task ∧
      g.step.role = o.role ∧ g.step.entry = o.entry

/-- A pull request event withdraws, as superseded, the start `o` owes at a place of the input task's reruns, of the
role of its step there: a reset of the task's approval withdraws the starts of its reruns that have not run before it
runs the first again (`supersedeReruns`; Go `core/workflow/approval.go` at CoreDeletions' 4d334b0d, `supersedeReruns`
and `rerunAgain`; LEGION 2026-12-20 07:20:53Z: a run's report counts only for the commit that run reviewed). -/
def RerunOweSuperseded (s : State) (e : Event) (o : Owed) : Prop :=
  e.kind = EventPullRequest ∧ ∃ t ∈ s.tasks, t.id = o.task ∧ o.place ∈ t.reruns ∧ (stepAt t o.place).2 = true ∧
    (stepAt t o.place).1.role = o.role

/-- A step moot names a task owed before the step or by an owe effect in it, by the cause of its word: an owe or a
held start of its place and role, where the event enters that task at that place (`MergeEntered`) and that role is
the role of the input task's step there (`C5Frames.RoleNamed`); a join of it, at an event that runs the settle pass
(`C5Frames.JoinedByEvent`); a taken merge of its place and role at a merging step of that role, or a merge into the
issue base of it, each where the event enters it there; its attestation wait at its place and role
(`AttestWaitCause`); a reset's withdrawal of a start at a place of its task's reruns (`RerunOweSuperseded`); the end of
its run at a settle; or, no longer wanted, its task's move off its place (`LeaveCause`). No step stops a task
(`NoStop`). -/
def StepMootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  ∃ o, (o ∈ s.owed ∨ OwedBy effs o) ∧
    f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
               episode := o.effect, by_ := f.moot.by_ } ∧
    (f.moot.by_ = Core.EntrySuperseded ∧
       ((∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧
           g.owe.place = o.place ∧ g.owe.role = o.role ∧ MergeEntered s e o.task o.place ∧
           C5Frames.RoleNamed s o.task o.place o.role ∨
         g.kind = EffectJoin ∧ g.join.task = o.task ∧ C5Frames.JoinedByEvent s e o.task) ∨
        MergeTakeCause s effs o ∧ MergeEntered s e o.task o.place ∨
        MergeBaseCause s e o ∧ MergeEntered s e o.task o.place ∨
        AttestWaitCause s e o ∨
        RerunOweSuperseded s e o) ∨
     f.moot.by_ = Core.RunEnd ∧ RunEnded e effs o ∨
     f.moot.by_ = Core.NoLongerWanted ∧ LeaveCause s e o)

def StartWithdrawalWord (w : Core.Withdrawal) : Prop :=
  w = Core.EntrySuperseded ∨ w = Core.RunEnd ∨ w = Core.TaskWithdrawn ∨ w = Core.NoLongerWanted

/-- The step enters task `task` again: it owes or holds a step of it, or takes its merge or enters its
merge place after its own pull request merged into the issue base, where the event enters it there. -/
def EnteredAgain (s : State) (e : Event) (effs : List Effect) (task : String) : Prop :=
  (∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = task ∧
    MergeEntered s e task g.owe.place) ∨
  (∃ g ∈ effs, g.kind = EffectTakeMerge ∧ g.step.task = task ∧ MergeEntered s e task g.step.place) ∨
  ∃ t ∈ s.tasks, t.id = task ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true ∧
    ∃ place, (stepAt t place).1.phase = Merging ∧ MergeEntered s e task place

/-- The step withdraws task `task` by `by_`: it enters it again (`NoStop`: no step stops a task). -/
def TaskWithdrawnBy (s : State) (e : Event) (effs : List Effect) (task : String) (by_ : Core.Withdrawal) : Prop :=
  by_ = Core.EntrySuperseded ∧ EnteredAgain s e effs task

/-- A pull request event withdraws, as superseded, the held start `w` at a place of the input task's reruns other than
its own place (`supersedeReruns`, the held starts of stale steps, `rerunWaits`; Go 4d334b0d). -/
def RerunStartSuperseded (s : State) (e : Event) (w : AgentWaiter) : Prop :=
  e.kind = EventPullRequest ∧ ∃ t ∈ s.tasks, t.id = w.task ∧ w.place ∈ t.reruns ∧ w.place ≠ t.«at»

/-- The step's event withdraws the held start `w` by `by_` (`doc.go`, "Rules of Step"): an agent-available fact of
the state's generation that finds `w` stale by its word (`staleWait`, doc.go 339-340); a stop or a new entry of `w`'s
task, by its word, and by `RunEnd` where `w` is of a prior generation; or a reset's withdrawal, as superseded, of a held
start of a stale step (`RerunStartSuperseded`). -/
def StartWithdrawn (s : State) (e : Event) (effs : List Effect) (w : AgentWaiter) (by_ : Core.Withdrawal) :
    Prop :=
  e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∧ by_ ≠ "" ∧ staleWait s w = by_ ∨
    (∃ word, TaskWithdrawnBy s e effs w.task word ∧
      (w.generation = s.generation ∧ by_ = word ∨ w.generation ≠ s.generation ∧ by_ = Core.RunEnd)) ∨
    RerunStartSuperseded s e w ∧
      (w.generation = s.generation ∧ by_ = Core.EntrySuperseded ∨ w.generation ≠ s.generation ∧ by_ = Core.RunEnd)

/-- A start moot names an open start that the step's event withdraws, by the word of that withdrawal. -/
def StartMootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  f.moot.kind = "start" ∧ ∃ w, NamesStart s effs f.moot.episode f.moot.subject w ∧
    StartWithdrawn s e effs w f.moot.by_

/-- Reports and pull-request events can end a round directly. A report, settle or sign-off can also end one
when its attestation pass rejoins the task. -/
def RoundEvent (e : Event) : Prop :=
  e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventSettle ∨ e.kind = EventSignOff

/-- INFRA-6532 spec R7 (revised 2026-12-19): the round obligation of an input task ends at a report or a pull request
event that settles its round (`endRound`), or at a report or a `Settle` whose attestation settle rejoins the task
(`rejoinAttester`), as a moot by `NoLongerWanted` (the shared leaf has no closer word) of kind `round`, of the subject
`roundSubject` of that task, and of an episode that is not 0. The class does not say that the episode is that task's
round in the input: that equality is not part of C5's class (C5's invariants follow each task's id, line and reruns from
the input, not its round, which `openRound` writes anew), and it is proved for the events that settle a round by the
step-level theorem (c) of `RoundObligation.lean`. -/
def RoundMootOK (s : State) (e : Event) (f : Effect) : Prop :=
  f.moot.kind = "round" ∧ RoundEvent e ∧ f.moot.by_ = Core.NoLongerWanted ∧
    f.moot.episode ≠ 0 ∧ ∃ u ∈ s.tasks, f.moot.subject = roundSubject s.issue u.id

def MootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  StepMootOK s e effs f ∨ StartMootOK s e effs f ∨ RoundMootOK s e f

def Paired (s : State) : List Effect → Prop
  | [] => True
  | [f] => f.kind ≠ EffectOpen ∧ expects s f = none
  | f :: g :: rest =>
    f.kind ≠ EffectOpen ∧
      match expects s f with
      | some o => g.kind = EffectOpen ∧ g.open = o ∧ Paired s rest
      | none => Paired s (g :: rest)

def Good (s : State) (e : Event) (effs : List Effect) : Prop :=
  Paired s effs ∧ (∀ f ∈ effs, f.kind = EffectClose → CloseOK s e effs f) ∧
    (∀ f ∈ effs, f.kind = EffectMoot → MootOK s e effs f)

/-- The fields of the pull request a merge's entry reads (`takesMergeAtMove`, `enterReady`), and its repository and
number. Since S3 the core writes the approval, why it last reset, the merger's mark and the reviews it consumed
(`tellMerger`, `startApproval`, `resetApproval`, `gatePull`, `changeOn`, `seenBy`), so `Ok` compares these alone with
the event's pull request. -/
def PullAs (p q : PullRequest) : Prop :=
  p.state = q.state ∧ p.mergedIntoIssueBase = q.mergedIntoIssueBase ∧ p.repo = q.repo ∧ p.number = q.number

theorem PullAs.refl (p : PullRequest) : PullAs p p := ⟨rfl, rfl, rfl, rfl⟩

theorem pullAs_of_eq {p p' q : PullRequest} (h : p' = p) (hp : PullAs p q) : PullAs p' q := h ▸ hp

/-- The invariant of a stepping of `e` from `s` whose applied keys are `A`. -/
structure Ok (s : State) (e : Event) (A : List Applied) (st : Stepping) : Prop where
  issue : st.s.issue = s.issue
  owner : st.s.owner = s.owner
  applied : st.s.applied = A
  good : Good s e st.effects
  owed : ∀ o ∈ st.s.owed, o ∈ s.owed ∨ OwedBy st.effects o
  lines : C5Frames.LinesFrom s st.s.tasks
  pull : PullAs st.s.pullRequest (EventPull s e)
  waiters : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s st.effects w
  generation : st.s.generation = s.generation
  settings : st.s.attests = s.attests ∧ st.s.lingers = s.lingers

/-- The plan's settings of a stepping built from `st` that kept them. -/
macro "ok_set" : tactic => `(tactic| first
  | exact ⟨rfl, rfl⟩
  | exact Ok.settings (by assumption)
  | (refine ⟨Eq.trans ?_ (Ok.settings (by assumption)).1, Eq.trans ?_ (Ok.settings (by assumption)).2⟩ <;>
     simp only [emit_eq, owe_eq, mootOwed_eq, closeOwed_eq]))

/-- The generation of a stepping built from `st` that kept the state's generation. -/
macro "ok_gen" : tactic => `(tactic| first
  | rfl
  | (refine Eq.trans ?_ (Ok.generation (by assumption)); rfl)
  | (refine Eq.trans ?_ (Ok.generation (by assumption));
     simp only [emit_eq, owe_eq, mootOwed_eq, closeOwed_eq]))

/-! ## Effect lists -/

theorem paired_cons_plain {s : State} {f : Effect} {l : List Effect} (hf : f.kind ≠ EffectOpen)
    (he : expects s f = none) (hl : Paired s l) : Paired s (f :: l) := by
  cases l with
  | nil => exact ⟨hf, he⟩
  | cons g rest => exact ⟨hf, by simp only [he]; exact hl⟩

theorem paired_pair {s : State} {f g : Effect} {o : Core.Open} {l : List Effect} (hf : f.kind ≠ EffectOpen)
    (he : expects s f = some o) (hg : g.kind = EffectOpen) (ho : g.open = o) (hl : Paired s l) :
    Paired s (f :: g :: l) := ⟨hf, by simp only [he]; exact ⟨hg, ho, hl⟩⟩

theorem paired_append (s : State) : ∀ (l1 l2 : List Effect), Paired s l1 → Paired s l2 → Paired s (l1 ++ l2)
  | [], _, _, h2 => h2
  | [_], _, ⟨hf, he⟩, h2 => paired_cons_plain hf he h2
  | f :: g :: rest, l2, ⟨hf, hm⟩, h2 => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      exact paired_cons_plain hf he (paired_append s (g :: rest) l2 hm h2)
    | some o =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      exact paired_pair hf he hg ho (paired_append s rest l2 hr h2)

theorem expects_none {s : State} {f : Effect} (h1 : ¬ (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry))
    (h3 : f.kind ≠ EffectAwaitAgent) : expects s f = none := by
  unfold expects
  simp only [h1, h3, false_and, ↓reduceIte]

theorem expects_quiet {s : State} {f : Effect} (h : Quiet f) : expects s f = none := by
  obtain ⟨-, -, -, h4, h5, h6⟩ := h
  unfold expects
  simp only [h4, h5, h6, or_self, false_and, ↓reduceIte]

theorem paired_next (s : State) : ∀ (l : List Effect), Paired s l →
    ∀ (i : Nat) (hi : i < l.length) (o : Core.Open), expects s l[i] = some o →
      ∃ g, l[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o
  | [], _, _, hi, _, _ => absurd hi (Nat.not_lt_zero _)
  | [f], ⟨_, he⟩, i, hi, o, h => by
    have : i = 0 := by simp at hi; omega
    subst this
    simp only [List.getElem_cons_zero] at h
    rw [he] at h
    cases h
  | f :: g :: rest, ⟨hf, hm⟩, i, hi, o, h => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      match i, hi, h with
      | 0, _, h =>
        simp only [List.getElem_cons_zero] at h
        rw [he] at h
        cases h
      | k + 1, hi, h =>
        simp only [List.getElem_cons_succ] at h
        obtain ⟨g', hg', h'⟩ := paired_next s (g :: rest) hm k (by simpa using hi) o h
        exact ⟨g', by simpa using hg', h'⟩
    | some o' =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      match i, hi, h with
      | 0, _, h =>
        simp only [List.getElem_cons_zero] at h
        rw [he] at h
        cases h
        exact ⟨g, rfl, hg, ho⟩
      | 1, _, h =>
        simp only [List.getElem_cons_succ, List.getElem_cons_zero] at h
        rw [expects_none (by rw [hg]; decide) (by rw [hg]; decide)] at h
        cases h
      | k + 2, hi, h =>
        simp only [List.getElem_cons_succ] at h
        obtain ⟨g', hg', h'⟩ := paired_next s rest hr k (by simp at hi; omega) o h
        exact ⟨g', by simpa using hg', h'⟩

theorem paired_prev (s : State) : ∀ (l : List Effect), Paired s l → ∀ (i : Nat) (hi : i < l.length),
    l[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < l.length) (o : Core.Open), j + 1 = i ∧ expects s l[j] = some o ∧ l[i].open = o
  | [], _, _, hi, _ => absurd hi (Nat.not_lt_zero _)
  | [f], ⟨hf, _⟩, i, hi, h => by
    have : i = 0 := by simp at hi; omega
    subst this
    exact absurd h hf
  | f :: g :: rest, ⟨hf, hm⟩, i, hi, h => by
    cases he : expects s f with
    | none =>
      simp only [he] at hm
      match i, hi, h with
      | 0, _, h => exact absurd h hf
      | k + 1, hi, h =>
        obtain ⟨j, hj, o, hjk, hje, hjo⟩ := paired_prev s (g :: rest) hm k (by simpa using hi) h
        exact ⟨j + 1, by simp at hj ⊢; omega, o, by omega, by simpa using hje, by simpa using hjo⟩
    | some o' =>
      simp only [he] at hm
      obtain ⟨hg, ho, hr⟩ := hm
      match i, hi, h with
      | 0, _, h => exact absurd h hf
      | 1, _, _ => exact ⟨0, by simp, o', rfl, he, ho⟩
      | k + 2, hi, h =>
        obtain ⟨j, hj, o, hjk, hje, hjo⟩ := paired_prev s rest hr k (by simp at hi; omega) h
        exact ⟨j + 2, by simp; omega, o, by omega, by simpa using hje, by simpa using hjo⟩

theorem paired_none_next {s : State} {l : List Effect} (hp : Paired s l) (i : Nat)
    (hi : i < l.length) (hn : expects s l[i] = none) (hnext : i + 1 < l.length) :
    l[i + 1].kind ≠ EffectOpen := by
  intro hk
  obtain ⟨j, hj, o, hji, he, _⟩ := paired_prev s l hp (i + 1) hnext hk
  have hji' : j = i := by omega
  subst j
  rw [hn] at he
  cases he

theorem OwedBy.mono {effs l : List Effect} {o : Owed} (h : OwedBy effs o) : OwedBy (effs ++ l) o := by
  obtain ⟨g, hg, rest⟩ := h
  exact ⟨g, List.mem_append_left _ hg, rest⟩

theorem SameStart.refl (w : AgentWaiter) : SameStart w w := ⟨rfl, rfl, rfl, rfl, rfl⟩

theorem SameStart.trans {a b c : AgentWaiter} (h1 : SameStart a b) (h2 : SameStart b c) : SameStart a c :=
  ⟨h1.1.trans h2.1, h1.2.1.trans h2.2.1, h1.2.2.1.trans h2.2.2.1, h1.2.2.2.1.trans h2.2.2.2.1,
   h1.2.2.2.2.trans h2.2.2.2.2⟩

theorem HeldIn.mono {effs l : List Effect} {w : AgentWaiter} (h : HeldIn effs w) (hs : ∀ g ∈ effs, g ∈ l) :
    HeldIn l w := by
  obtain ⟨g, hg, rest⟩ := h
  exact ⟨g, hs g hg, rest⟩

theorem HeldIn.congr {effs : List Effect} {w0 w : AgentWaiter} (h : HeldIn effs w0) (hs : SameStart w0 w) :
    HeldIn effs w := by
  obtain ⟨g, hg, h1, h2, h3, h4, h5, h6⟩ := h
  exact ⟨g, hg, h1, h2.trans hs.1, h3.trans hs.2.1, h4.trans hs.2.2.1, h5.trans hs.2.2.2.1, h6.trans hs.2.2.2.2⟩

/-- Each held start of `b` is one of `a`, or one an `await_agent` of `tail` holds. -/
def WaitersFrom (a : List AgentWaiter) (tail : List Effect) (b : List AgentWaiter) : Prop :=
  ∀ w ∈ b, (∃ w0 ∈ a, SameStart w0 w) ∨ HeldIn tail w

theorem WaitersFrom.refl (a : List AgentWaiter) (tail : List Effect) : WaitersFrom a tail a :=
  fun w hw => Or.inl ⟨w, hw, SameStart.refl w⟩

theorem WaitersFrom.of_eq {a b : List AgentWaiter} {tail : List Effect} (h : b = a) : WaitersFrom a tail b :=
  h ▸ WaitersFrom.refl a tail

theorem WaitersFrom.of_sub {a b : List AgentWaiter} {tail : List Effect} (h : ∀ w ∈ b, w ∈ a) :
    WaitersFrom a tail b :=
  fun w hw => Or.inl ⟨w, h w hw, SameStart.refl w⟩

theorem WaitersFrom.mono {a b : List AgentWaiter} {t t' : List Effect} (h : WaitersFrom a t b)
    (hs : ∀ g ∈ t, g ∈ t') : WaitersFrom a t' b :=
  fun w hw => (h w hw).imp id fun hh => hh.mono hs

theorem WaitersFrom.trans {a b c : List AgentWaiter} {t : List Effect} (h1 : WaitersFrom a [] b)
    (h2 : WaitersFrom b t c) : WaitersFrom a t c := by
  intro w hw
  rcases h2 w hw with ⟨w1, h1', hs⟩ | hh
  · rcases h1 w1 h1' with ⟨w0, h0, hs0⟩ | ⟨g, hg, -⟩
    · exact Or.inl ⟨w0, h0, hs0.trans hs⟩
    · cases hg
  · exact Or.inr hh

/-- The held starts after a step that kept or added to `a`'s, with effects `effs ++ tail`, are open. -/
theorem waiters_after {s : State} {effs tail : List Effect} {a b : List AgentWaiter}
    (h : ∀ w ∈ a, w.episode = 0 ∨ StartOpen s effs w) (hw : WaitersFrom a tail b) :
    ∀ w ∈ b, w.episode = 0 ∨ StartOpen s (effs ++ tail) w := by
  intro w hw'
  rcases hw w hw' with ⟨w0, h0, hs⟩ | hh
  · rcases h w0 h0 with hz | ⟨w1, h1, hs1⟩ | hh
    · exact Or.inl (hs.1.symm.trans hz)
    · exact Or.inr (Or.inl ⟨w1, h1, hs1.trans hs⟩)
    · exact Or.inr (Or.inr ((hh.congr hs).mono fun g hg => List.mem_append_left _ hg))
  · exact Or.inr (Or.inr (hh.mono fun g hg => List.mem_append_right _ hg))

theorem Ok.waitersAppend {s : State} {e : Event} {A : List Applied} {st : Stepping} (h : Ok s e A st)
    (l : List Effect) : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s (st.effects ++ l) w :=
  waiters_after h.waiters (WaitersFrom.refl _ l)

theorem waiters_init (s : State) (effs : List Effect) :
    ∀ w ∈ s.agentWaiters, w.episode = 0 ∨ StartOpen s effs w :=
  fun w hw => Or.inr (Or.inl ⟨w, hw, SameStart.refl w⟩)

theorem NamesStart.mono {effs l : List Effect} {ep : Core.EffectID} {sub : String} {w : AgentWaiter}
    (hs : ∀ g ∈ effs, g ∈ l) (h : NamesStart s effs ep sub w) : NamesStart s l ep sub w :=
  ⟨h.1, h.2.1.imp id fun hh => hh.mono hs, h.2.2⟩

theorem EnteredAgain.mono {effs l : List Effect} {task : String} (hs : ∀ g ∈ effs, g ∈ l)
    (h : EnteredAgain s e effs task) : EnteredAgain s e l task := by
  rcases h with ⟨g, hg, hk⟩ | ⟨g, hg, hk⟩ | h
  · exact Or.inl ⟨g, hs g hg, hk⟩
  · exact Or.inr (Or.inl ⟨g, hs g hg, hk⟩)
  · exact Or.inr (Or.inr h)

theorem TaskWithdrawnBy.mono {effs l : List Effect} {task : String} {by_ : Core.Withdrawal}
    (hs : ∀ g ∈ effs, g ∈ l) (h : TaskWithdrawnBy s e effs task by_) : TaskWithdrawnBy s e l task by_ := by
  obtain ⟨hb, h⟩ := h
  exact ⟨hb, h.mono hs⟩

theorem StartWithdrawn.mono {effs l : List Effect} {w : AgentWaiter} {by_ : Core.Withdrawal}
    (hs : ∀ g ∈ effs, g ∈ l) (h : StartWithdrawn s e effs w by_) : StartWithdrawn s e l w by_ := by
  rcases h with h | ⟨word, hw, hg⟩ | h
  · exact Or.inl h
  · exact Or.inr (Or.inl ⟨word, hw.mono hs, hg⟩)
  · exact Or.inr (Or.inr h)

theorem StartWithdrawn.word {effs : List Effect} {w : AgentWaiter} {by_ : Core.Withdrawal}
    (h : StartWithdrawn s e effs w by_) : StartWithdrawalWord by_ := by
  unfold StartWithdrawalWord
  rcases h with ⟨-, -, h⟩ | ⟨word, hw, hg⟩ | ⟨-, ⟨-, rfl⟩ | ⟨-, rfl⟩⟩
  · obtain ⟨hne, hb⟩ := h
    have hc : by_ = Core.RunEnd ∨ by_ = Core.TaskWithdrawn ∨
        by_ = Core.EntrySuperseded ∨ by_ = Core.NoLongerWanted ∨ by_ = "" := by
      rw [← hb]
      unfold staleWait
      repeat' split
      all_goals simp
    rcases hc with h | h | h | h | h
    all_goals first | exact absurd h hne | simp [h]
  · rcases hg with ⟨-, rfl⟩ | ⟨-, h⟩
    · obtain ⟨h, -⟩ := hw
      simp [h]
    · simp [h]
  · simp
  · simp

theorem MootOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l') (h : MootOK s e l f) :
    MootOK s e l' f := by
  rcases h with ⟨o, ho, hf, h⟩ | ⟨hk, w, hn, hw⟩ | hr
  · left
    refine ⟨o, ho.imp id fun ⟨g, hg, r⟩ => ⟨g, hs g hg, r⟩, hf, ?_⟩
    rcases h with ⟨hb, h⟩ | ⟨hb, hev, hent, g, hg, hk⟩ | hl
    · refine Or.inl ⟨hb, ?_⟩
      rcases h with ⟨g, hg, hk⟩ | ⟨⟨⟨g, hg, hk⟩, hmg⟩, hen⟩ | h
      · exact Or.inl ⟨g, hs g hg, hk⟩
      · exact Or.inr (Or.inl ⟨⟨⟨g, hs g hg, hk⟩, hmg⟩, hen⟩)
      · exact Or.inr (Or.inr h)
    · exact Or.inr (Or.inl ⟨hb, hev, hent, g, hs g hg, hk⟩)
    · exact Or.inr (Or.inr hl)
  · exact Or.inr (Or.inl ⟨hk, w, hn.mono hs, hw.mono hs⟩)
  · exact Or.inr (Or.inr hr)

theorem CloseOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l')
    (h : CloseOK s e l f) : CloseOK s e l' f := by
  rcases h with h | ⟨hk, ho, w, hn, ha⟩
  · exact Or.inl h
  · exact Or.inr ⟨hk, ho, w, hn.mono hs, ha⟩

theorem MootOK.kind {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind = ObligationStep ∨ f.moot.kind = "start" ∨ f.moot.kind = "round" := by
  rcases h with ⟨_, _, hm, _⟩ | hk | hr
  · exact Or.inl (by rw [hm])
  · exact Or.inr (Or.inl hk.1)
  · exact Or.inr (Or.inr hr.1)

theorem MootOK.not_notice {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind ≠ ObligationNotice := by
  rcases h.kind with hk | hk | hk <;> rw [hk] <;> decide


theorem good_nil {s : State} {e : Event} : Good s e [] := ⟨trivial, by simp, by simp⟩

/-- `l` appended after `effs`: its closes are allowed, and its moots are of tasks owed before or in `effs ++ l`. -/
theorem good_append {s : State} {e : Event} {effs l : List Effect} (h1 : Good s e effs) (hp : Paired s l)
    (hc : ∀ f ∈ l, f.kind = EffectClose → CloseOK s e (effs ++ l) f)
    (hm : ∀ f ∈ l, f.kind = EffectMoot → MootOK s e (effs ++ l) f) :
    Good s e (effs ++ l) := by
  refine ⟨paired_append s _ _ h1.1 hp, ?_, ?_⟩
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact (h1.2.1 f hf hk).mono fun g hg => List.mem_append_left _ hg
    · exact hc f hf hk
  · intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact (h1.2.2 f hf hk).mono fun g hg => List.mem_append_left _ hg
    · exact hm f hf hk

theorem ok_emit {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hq : Quiet f) : Ok s e A (emit st f).2 := by
  have hq' : Quiet { f with id := st.s.lastEffect + 1 } := hq
  refine ⟨h.issue, h.owner, h.applied, ?_, ?_, h.lines, h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · refine good_append h.good (paired_cons_plain hq'.1 (expects_quiet hq') trivial) ?_ ?_
    · intro g hg hk
      simp only [List.mem_singleton] at hg
      subst hg
      exact absurd hk hq'.2.1
    · intro g hg hk
      simp only [List.mem_singleton] at hg
      subst hg
      exact absurd hk hq'.2.2.1
  · intro o ho
    exact (h.owed o ho).imp id OwedBy.mono

theorem ok_resend {s : State} {e : Event} {A : List Applied} {st : Stepping} {o : Owe}
    (h : Ok s e A st) (hr : o.resent = true) :
    Ok s e A (emit st { (default : Effect) with kind := EffectOweEntry, owe := o }).2 := by
  refine ⟨h.issue, h.owner, h.applied, ?_, ?_, h.lines, h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · refine good_append h.good (paired_cons_plain (by change EffectOweEntry ≠ EffectOpen; decide)
      (by simp [expects, hr, EffectOweEntry, EffectAwaitAgent]) trivial) ?_ ?_
    · intro f hf hk
      simp only [List.mem_singleton] at hf
      subst f
      exact absurd hk (show EffectOweEntry ≠ EffectClose by decide)
    · intro f hf hk
      simp only [List.mem_singleton] at hf
      subst f
      exact absurd hk (show EffectOweEntry ≠ EffectMoot by decide)
  · intro o' ho
    exact (h.owed o' ho).imp id OwedBy.mono

theorem ok_owe {s : State} {e : Event} {A : List Applied} {st : Stepping} {k : EffectKind} {o : Owe}
    (h : Ok s e A st) (hk : k = EffectOweTask ∨ k = EffectOweEntry) (hr : o.resent = false) :
    Ok s e A (owe st k o) := by
  rw [owe_eq]
  have hne : k ≠ EffectOpen := by rcases hk with rfl | rfl <;> decide
  have hc : k ≠ EffectClose := by rcases hk with rfl | rfl <;> decide
  have hmo : k ≠ EffectMoot := by rcases hk with rfl | rfl <;> decide
  refine ⟨h.issue, h.owner, h.applied, ?_, ?_, h.lines, h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · refine good_append h.good (paired_pair hne (o := ?_) ?_ rfl ?_ trivial) ?_ ?_
    · exact { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
              episode := st.s.lastEffect + 1, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 }
    · simp only [expects, hk, hr, and_self, ↓reduceIte]
    · simp only [owedEffects, h.issue, h.owner]
    · intro f hf hfk
      simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hfk hc
      · exact absurd hfk (show EffectOpen ≠ EffectClose by decide)
    · intro f hf hfk
      simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hfk hmo
      · exact absurd hfk (show EffectOpen ≠ EffectMoot by decide)
  · intro o' ho'
    rcases List.mem_append.mp ho' with ho' | ho'
    · exact (h.owed o' ho').imp id OwedBy.mono
    · simp only [List.mem_singleton] at ho'
      subst ho'
      exact Or.inr ⟨_, List.mem_append_right _ List.mem_cons_self, hk, hr, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- A `Close` the step may emit (`CloseOK`), appended. -/
theorem ok_closeEmit {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hk : f.kind = EffectClose) (hc : CloseOK s e st.effects f) : Ok s e A (emit st f).2 := by
  have hk' : ({ f with id := st.s.lastEffect + 1 } : Effect).kind = EffectClose := hk
  refine ⟨h.issue, h.owner, h.applied, good_append h.good (paired_cons_plain ?_ ?_ trivial) ?_ ?_, ?_, h.lines,
    h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · rw [hk']; decide
  · exact expects_none (by rw [hk']; decide) (by rw [hk']; decide)
  · intro g hg _
    simp only [List.mem_singleton] at hg
    subst hg
    exact hc.mono fun x hx => List.mem_append_left _ hx
  · intro g hg hm
    simp only [List.mem_singleton] at hg
    subst hg
    exact absurd (hk'.symm.trans hm) (by decide)
  · intro o ho
    exact (h.owed o ho).imp id OwedBy.mono

/-- A `Moot` the step may emit (`MootOK`), appended. -/
theorem ok_mootEmit {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hk : f.kind = EffectMoot) (hm : MootOK s e st.effects f) : Ok s e A (emit st f).2 := by
  have hk' : ({ f with id := st.s.lastEffect + 1 } : Effect).kind = EffectMoot := hk
  refine ⟨h.issue, h.owner, h.applied, good_append h.good (paired_cons_plain ?_ ?_ trivial) ?_ ?_, ?_, h.lines,
    h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · rw [hk']; decide
  · exact expects_none (by rw [hk']; decide) (by rw [hk']; decide)
  · intro g hg hc
    simp only [List.mem_singleton] at hg
    subst hg
    exact absurd (hk'.symm.trans hc) (by decide)
  · intro g hg _
    simp only [List.mem_singleton] at hg
    subst hg
    exact hm.mono fun x hx => List.mem_append_left _ hx
  · intro o ho
    exact (h.owed o ho).imp id OwedBy.mono

/-! ## Stepping through the copy's helpers -/

/-- `Ok` of the stepping a `Bool × Stepping` helper returns. -/
def OkP (s : State) (e : Event) (A : List Applied) (p : Bool × Stepping) : Prop := Ok s e A p.2

/-- `Ok` of what a loop's pass hands on. -/
def OkStep (s : State) (e : Event) (A : List Applied) : ForInStep Stepping → Prop
  | .yield y => Ok s e A y
  | .done y => Ok s e A y

theorem ok_ite {s : State} {e : Event} {A : List Applied} {a b : Stepping} {c : Prop} [Decidable c]
    (ha : Ok s e A a) (hb : Ok s e A b) : Ok s e A (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- `Ok` of a stepping built from `x` by a record update: its tasks linked, and its pull request as `x`'s where `Ok`
reads it. -/
theorem ok_write {s : State} {e : Event} {A : List Applied} {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {pr : PullRequest} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {planRoles : List String} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker}
    {at' : Core.Time}
    (h : Ok s e A x) (hlines : C5Frames.LinesFrom s tasks)
    (hpull : PullAs x.s.pullRequest (EventPull s e) → PullAs pr (EventPull s e)) :
    Ok s e A ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests, evidence, told,
      pr, implementer, movedAt, tasks, runs, rows, x.s.applied, x.s.owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand, x.s.awaitingPerson,
      x.s.ownState, openStep, lostWorkers, x.s.attestationRun⟩, x.effects, at'⟩ :=
  ⟨h.issue, h.owner, h.applied, h.good, h.owed, hlines, hpull h.pull, h.waiters, h.generation, h.settings⟩

theorem ok_update {s : State} {e : Event} {A : List Applied} {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker} {attestationRun : Run}
    {at' : Core.Time}
    (h : Ok s e A x) (hlines : C5Frames.LinesFrom s tasks) :
    Ok s e A ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests, evidence, told,
      x.s.pullRequest, implementer, movedAt, tasks, runs, rows, x.s.applied, x.s.owed, lastEffect, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand, x.s.awaitingPerson,
      x.s.ownState, openStep, lostWorkers, attestationRun⟩, x.effects, at'⟩ :=
  ⟨h.issue, h.owner, h.applied, h.good, h.owed, hlines, h.pull, h.waiters, h.generation, h.settings⟩

theorem ok_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping} {k : Stepping → Id Stepping}
    (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → Ok s e A (k y)) : Ok s e A (m >>= k) := hk _ hm

theorem okP_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)}
    (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → OkP s e A (k y)) : OkP s e A (m >>= k : Id (Bool × Stepping)) :=
  hk _ hm

theorem ok_pure {s : State} {e : Event} {A : List Applied} {x : Stepping} (h : Ok s e A x) :
    Ok s e A (pure x : Id Stepping) := h

theorem ok_run {s : State} {e : Event} {A : List Applied} {x : Id Stepping} (h : Ok s e A x) : Ok s e A (Id.run x) := h

theorem okP_run {s : State} {e : Event} {A : List Applied} {x : Id (Bool × Stepping)} (h : OkP s e A x) :
    OkP s e A (Id.run x) := h

theorem okP_pure {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} (h : Ok s e A x) :
    OkP s e A (pure (b, x) : Id (Bool × Stepping)) := h

theorem okP_mk {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} (h : Ok s e A x) :
    OkP s e A (b, x) := h

theorem okP_ite {s : State} {e : Event} {A : List Applied} {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c]
    (ha : OkP s e A a) (hb : OkP s e A b) : OkP s e A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ok_forIn {α : Type} {s : State} {e : Event} {A : List Applied} {init : Stepping} {l : List α}
    {f : α → Stepping → Id (ForInStep Stepping)} (h0 : Ok s e A init)
    (hf : ∀ a ∈ l, ∀ y, Ok s e A y → OkStep s e A (f a y)) : Ok s e A (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-- `Ok` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def OkStepM (s : State) (e : Event) (A : List Applied) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ok s e A z.1
  | .done z => Ok s e A z.1

theorem ok_forIn_fst {α β : Type} {s : State} {e : Event} {A : List Applied} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ok s e A init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ok s e A y.1 → OkStepM s e A (f a y)) :
    Ok s e A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem ok_bind_fst {β : Type} {s : State} {e : Event} {A : List Applied} {m : Id (Stepping × β)}
    {k : Stepping × β → Id Stepping} (hm : Ok s e A (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ok s e A y.1 → Ok s e A (k y)) : Ok s e A (m >>= k : Id Stepping) := hk _ hm

theorem okStepM_yield {β : Type} {s : State} {e : Event} {A : List Applied} {a : Stepping} {b : β} (h : Ok s e A a) :
    OkStepM s e A (pure (ForInStep.yield ⟨a, b⟩) : Id _) := h

theorem okStepM_done {β : Type} {s : State} {e : Event} {A : List Applied} {a : Stepping} {b : β} (h : Ok s e A a) :
    OkStepM s e A (pure (ForInStep.done ⟨a, b⟩) : Id _) := h

theorem okStepM_yield_var {β : Type} {s : State} {e : Event} {A : List Applied} {y : Stepping × β}
    (h : Ok s e A y.1) : OkStepM s e A (pure (ForInStep.yield y) : Id _) := h

theorem okStepM_done_var {β : Type} {s : State} {e : Event} {A : List Applied} {y : Stepping × β}
    (h : Ok s e A y.1) : OkStepM s e A (pure (ForInStep.done y) : Id _) := h

theorem okStep_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping}
    {k : Stepping → Id (ForInStep Stepping)} (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → OkStep s e A (k y)) :
    OkStep s e A (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem okStep_yield {s : State} {e : Event} {A : List Applied} {y : Stepping} (h : Ok s e A y) :
    OkStep s e A (pure (ForInStep.yield y) : Id _) := h

theorem okStep_done {s : State} {e : Event} {A : List Applied} {y : Stepping} (h : Ok s e A y) :
    OkStep s e A (pure (ForInStep.done y) : Id _) := h

theorem okStep_ite {s : State} {e : Event} {A : List Applied} {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (ha : OkStep s e A a) (hb : OkStep s e A b) : OkStep s e A (if c then a else b) := by
  split
  · exact ha
  · exact hb

theorem ok_emit' {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hq : quietKind f.kind = true) : Ok s e A (emit st f).2 := ok_emit h (quiet_of hq)

theorem Ok.tellEnded {s : State} {e : Event} {A : List Applied} {st : Stepping} {n : Notice} (h : Ok s e A st) :
    Ok s e A (tellEnded st n) := by
  unfold Workflow.tellEnded
  split
  · exact ok_emit' h rfl
  · exact h


/-- `Ok` of an early return a loop may hold. -/
def OptOk (s : State) (e : Event) (A : List Applied) (o : Option (Bool × Stepping)) : Prop :=
  ∀ r, o = some r → OkP s e A r

/-- `OptOk` of what a pass of an early-returning loop hands on. -/
def OptOkStep (s : State) (e : Event) (A : List Applied) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptOk s e A z.1
  | .done z => OptOk s e A z.1

theorem optOk_forIn {α β : Type} {s : State} {e : Event} {A : List Applied} {init : Option (Bool × Stepping) × β}
    {l : List α} {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptOk s e A init.1) (hf : ∀ a ∈ l, ∀ y : Option (Bool × Stepping) × β, OptOk s e A y.1 → OptOkStep s e A (f a y)) :
    OptOk s e A (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem okP_bind_early {β : Type} {s : State} {e : Event} {A : List Applied} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptOk s e A (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptOk s e A y.1 → OkP s e A (k y)) :
    OkP s e A (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optOkStep_done {β : Type} {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} {c : β}
    (h : Ok s e A x) : OptOkStep s e A (pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optOkStep_yield_none {β : Type} {s : State} {e : Event} {A : List Applied} {c : β} :
    OptOkStep s e A (pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optOkStep_yield_same {β : Type} {s : State} {e : Event} {A : List Applied} {o : Option (Bool × Stepping)} {c : β}
    (h : OptOk s e A o) : OptOkStep s e A (pure (ForInStep.yield (o, c)) : Id _) := h

theorem optOk_some {s : State} {e : Event} {A : List Applied} {o : Option (Bool × Stepping)} {r : Bool × Stepping}
    (h : OptOk s e A o) (hr : o = some r) : OkP s e A (pure r : Id (Bool × Stepping)) := h r hr

theorem optOk_none {s : State} {e : Event} {A : List Applied} : OptOk s e A none := by
  intro r hr
  cases hr

/-! ## The busy agent's held start

The functions of the held start, each by its own loop: the waiter-only functions keep every field `Ok`
reads (`Keeps`), and the withdrawals append only start moots (`StartMoots`). -/

/-- A predicate every pass of a loop keeps holds of what the loop hands back. -/
theorem forIn_inv {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

/-- `b` keeps every field of `a` that `Ok` reads. -/
structure Keeps (a b : Stepping) : Prop where
  issue : b.s.issue = a.s.issue
  owner : b.s.owner = a.s.owner
  applied : b.s.applied = a.s.applied
  owed : b.s.owed = a.s.owed
  tasks : b.s.tasks = a.s.tasks
  pull : b.s.pullRequest = a.s.pullRequest
  effects : b.effects = a.effects
  generation : b.s.generation = a.s.generation
  waiters : WaitersFrom a.s.agentWaiters [] b.s.agentWaiters
  settings : b.s.attests = a.s.attests ∧ b.s.lingers = a.s.lingers

theorem Keeps.refl (a : Stepping) : Keeps a a :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem Keeps.trans {a b c : Stepping} (h1 : Keeps a b) (h2 : Keeps b c) : Keeps a c :=
  ⟨h2.issue.trans h1.issue, h2.owner.trans h1.owner, h2.applied.trans h1.applied, h2.owed.trans h1.owed,
   h2.tasks.trans h1.tasks, h2.pull.trans h1.pull, h2.effects.trans h1.effects, h2.generation.trans h1.generation,
   h1.waiters.trans h2.waiters, ⟨h2.settings.1.trans h1.settings.1, h2.settings.2.trans h1.settings.2⟩⟩

theorem Ok.keeps {a b : Stepping} (h : Ok s e A a) (hk : Keeps a b) : Ok s e A b := by
  refine ⟨hk.issue.trans h.issue, hk.owner.trans h.owner, hk.applied.trans h.applied, ?_, ?_, ?_,
    pullAs_of_eq hk.pull h.pull, fun w hw => ?_, hk.generation.trans h.generation,
    ⟨hk.settings.1.trans h.settings.1, hk.settings.2.trans h.settings.2⟩⟩
  · rw [hk.effects]; exact h.good
  · intro o ho
    rw [hk.effects]
    rw [hk.owed] at ho
    exact h.owed o ho
  · rw [hk.tasks]; exact h.lines
  · have hw' := waiters_after h.waiters hk.waiters w hw
    rw [List.append_nil] at hw'
    rw [hk.effects]
    exact hw'

theorem waiters_removeAgentWait (st : Stepping) (i : Nat) {tail : List Effect} :
    WaitersFrom st.s.agentWaiters tail (st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1)) :=
  WaitersFrom.of_sub fun _ hw => (List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop

theorem keeps_forgetRunningAgent (st : Stepping) (task : String) : Keeps st (forgetRunningAgent st task) := by
  unfold forgetRunningAgent
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem forgetRunningAgent_tasks (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.tasks = st.s.tasks := (keeps_forgetRunningAgent st task).tasks

theorem keeps_clearSignOff (st : Stepping) (t : Task) : Keeps st (clearSignOff st t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq st t
  rw [hr]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem keeps_rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Keeps st (rememberRunningAgent st t step claim) := by
  unfold rememberRunningAgent
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem keeps_rememberHeldRetroAgent (st : Stepping) (task : String) :
    Keeps st (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  repeat' (first | dsimp only | split)
  all_goals first | exact Keeps.refl _ | exact keeps_rememberRunningAgent _ _ _ _

theorem keeps_removeAgentWait (st : Stepping) (i : Nat) : Keeps st (removeAgentWait st i) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, waiters_removeAgentWait st i, ⟨rfl, rfl⟩⟩

theorem keeps_setAgentWaitFailure (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    Keeps st (setAgentWaitFailure st episode failed) := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  split
  · rename_i r hr
    refine (forIn_inv (fun b : Option Stepping × Nat => ∀ r, b.1 = some r → Keeps st r)
      (fun _ h => by cases h) ?_) r hr
    intro w hwm b _
    split
    · intro r hr
      cases hr
      refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun x hx => Or.inl ?_, ⟨rfl, rfl⟩⟩
      rcases List.mem_or_eq_of_mem_set hx with hx | rfl
      · exact ⟨x, hx, SameStart.refl x⟩
      · exact ⟨w, hwm, rfl, rfl, rfl, rfl, rfl⟩
    · intro r hr
      cases hr
  · exact Keeps.refl _

theorem Ok.forgetRunningAgent {st : Stepping} {task : String} (h : Ok s e A st) :
    Ok s e A (forgetRunningAgent st task) := h.keeps (keeps_forgetRunningAgent st task)

theorem Ok.clearSignOff {st : Stepping} {t : Task} (h : Ok s e A st) : Ok s e A (clearSignOff st t) :=
  h.keeps (keeps_clearSignOff st t)

theorem Ok.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ok s e A st) :
    Ok s e A (rememberRunningAgent st t step claim) := h.keeps (keeps_rememberRunningAgent st t step claim)

theorem Ok.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ok s e A st) :
    Ok s e A (rememberHeldRetroAgent st task) := h.keeps (keeps_rememberHeldRetroAgent st task)

theorem Ok.removeAgentWait {st : Stepping} {i : Nat} (h : Ok s e A st) :
    Ok s e A (removeAgentWait st i) := h.keeps (keeps_removeAgentWait st i)

theorem Ok.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ok s e A st) :
    Ok s e A (setAgentWaitFailure st episode failed) := h.keeps (keeps_setAgentWaitFailure st episode failed)

theorem paired_moots {s : State} : ∀ {l : List Effect}, (∀ f ∈ l, f.kind = EffectMoot) → Paired s l
  | [], _ => trivial
  | f :: l, h => by
    have hk := h f List.mem_cons_self
    exact paired_cons_plain (by rw [hk]; decide) (expects_none (by rw [hk]; decide) (by rw [hk]; decide))
      (paired_moots fun g hg => h g (List.mem_cons_of_mem _ hg))

/-- `b` is `a` and then start moots whose `Moot`s satisfy `P`, holding some of `a`'s held starts; no other field `Ok`
reads changes. -/
structure StartMoots (a b : Stepping) (P : Core.Moot → Prop) : Prop where
  issue : b.s.issue = a.s.issue
  owner : b.s.owner = a.s.owner
  applied : b.s.applied = a.s.applied
  owed : b.s.owed = a.s.owed
  tasks : b.s.tasks = a.s.tasks
  pull : b.s.pullRequest = a.s.pullRequest
  generation : b.s.generation = a.s.generation
  waiters : ∀ w ∈ b.s.agentWaiters, w ∈ a.s.agentWaiters
  effects : ∃ l, b.effects = a.effects ++ l ∧ ∀ f ∈ l, f.kind = EffectMoot ∧ P f.moot
  settings : b.s.attests = a.s.attests ∧ b.s.lingers = a.s.lingers

theorem StartMoots.refl (a : Stepping) (P : Core.Moot → Prop) : StartMoots a a P :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, fun _ hw => hw, ⟨[], by rw [List.append_nil], by simp⟩, ⟨rfl, rfl⟩⟩

theorem StartMoots.removeAgentWait {a b : Stepping} {P : Core.Moot → Prop} (h : StartMoots a b P) (i : Nat) :
    StartMoots a (removeAgentWait b i) P :=
  ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation,
    fun w hw => h.waiters w ((List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop), h.effects,
    h.settings⟩

/-- A held start a moot names, `l.getD i default` with a nonzero episode, is one of `l`. -/
theorem waiter_mem {l : List AgentWaiter} {i : Nat} (h : (l.getD i default).episode ≠ 0) :
    l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD] at h ⊢
  cases hi : l[i]? with
  | none => rw [hi] at h; exact absurd rfl h
  | some w => exact List.mem_of_getElem? hi

theorem StartMoots.mootAgentWait {a b : Stepping} {P : Core.Moot → Prop} (h : StartMoots a b P) (i : Nat)
    (by_ : Core.Withdrawal)
    (hP : P { kind := "start", subject := agentWaitSubject b.s.issue (b.s.agentWaiters.getD i default),
              episode := (b.s.agentWaiters.getD i default).episode, by_ }) :
    StartMoots a (mootAgentWait b i by_) P := by
  obtain ⟨l, hl, hk⟩ := h.effects
  show StartMoots a (Workflow.removeAgentWait (emit b _).2 i) P
  rw [emit_eq]
  refine ⟨h.issue, h.owner, h.applied, h.owed, h.tasks, h.pull, h.generation,
    fun w hw => h.waiters w ((List.mem_append.mp hw).elim List.mem_of_mem_take List.mem_of_mem_drop),
    ⟨l ++ [_], by simp only [Workflow.removeAgentWait, hl, List.append_assoc]; rfl, ?_⟩, h.settings⟩
  intro f hf
  rcases List.mem_append.mp hf with hf | hf
  · exact hk f hf
  · simp only [List.mem_singleton] at hf
    subst hf
    exact ⟨rfl, hP⟩

/-- The start moot `mootAgentTask` emits for a held start of `a`'s task `task`: by `by_`, or by `RunEnd`
where the start is of a prior generation. -/
def TaskMoot (a : Stepping) (task : String) (by_ : Core.Withdrawal) (m : Core.Moot) : Prop :=
  ∃ w ∈ a.s.agentWaiters, w.task = task ∧ w.episode ≠ 0 ∧
    m = { kind := "start", subject := agentWaitSubject a.s.issue w, episode := w.episode,
          by_ := if w.generation != a.s.generation then Core.RunEnd else by_ }

theorem startMoots_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    StartMoots st (mootAgentTask st task by_) (TaskMoot st task by_) := by
  unfold mootAgentTask withdrawAgentWaits
  simp only [Id.run_bind]
  refine forIn_inv (fun b : Stepping × Nat => StartMoots st b.1 (TaskMoot st task by_)) (StartMoots.refl _ _) ?_
  intro _ _ b hb
  split
  · exact hb
  · next hne =>
    split
    · exact hb.removeAgentWait _
    · next hz =>
      have hz' : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by simpa using hz
      refine hb.mootAgentWait _ _ ⟨_, hb.waiters _ (waiter_mem hz'), by simpa using hne, hz', ?_⟩
      rw [hb.issue, hb.generation]

theorem mootAgentTask_tasks (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks := (startMoots_mootAgentTask st task by_).tasks

/-- An open held start, named by its episode and subject: as the input's start, or as held in `F`. -/
theorem open_names {E F : List Effect} {w : AgentWaiter} (hE : ∀ g ∈ E, g ∈ F) (hep : w.episode ≠ 0)
    (ho : StartOpen s E w) :
    ∃ w', NamesStart s F w.episode (startSubject s.issue w.task w.place w.role) w' ∧ SameStart w' w := by
  rcases ho with ⟨w0, h0, hs⟩ | hh
  · exact ⟨w0, ⟨fun h => hep (hs.1 ▸ h), Or.inl h0, hs.1.symm, by rw [hs.2.1, hs.2.2.1, hs.2.2.2.1]⟩, hs⟩
  · exact ⟨w, ⟨hep, Or.inr (hh.mono hE), rfl, rfl⟩, SameStart.refl w⟩

/-- A start moot of a held start of `a`'s task is `MootOK` in a later list `F` that stops or enters the
task again by the moot's word, where `a`'s held starts are open in `E ⊆ F`. -/
theorem taskMoot_ok {a : Stepping} {task : String} {by_ : Core.Withdrawal} {E F : List Effect} {f : Effect}
    (hi : a.s.issue = s.issue) (hg : a.s.generation = s.generation)
    (hw : ∀ w ∈ a.s.agentWaiters, w.episode = 0 ∨ StartOpen s E w) (hE : ∀ g ∈ E, g ∈ F)
    (hc : TaskWithdrawnBy s e F task by_) (hm : TaskMoot a task by_ f.moot) : MootOK s e F f := by
  obtain ⟨w, hwm, hwt, hep, hfm⟩ := hm
  rcases hw w hwm with hz | ho
  · exact absurd hz hep
  obtain ⟨w', hn, hs⟩ := open_names hE hep ho
  refine Or.inr (Or.inl ⟨by rw [hfm], w', ?_, ?_⟩)
  · rw [hfm]
    simpa only [agentWaitSubject, startSubject, hi] using hn
  · rw [hfm]
    refine Or.inr (Or.inl ⟨by_, by rw [hs.2.1, hwt]; exact hc, ?_⟩)
    simp only [hs.2.2.2.2, hg]
    by_cases hgen : w.generation = s.generation
    · exact Or.inl ⟨hgen, by simp [hgen]⟩
    · exact Or.inr ⟨hgen, by simp [hgen]⟩

/-- `st` is `Ok` but for start moots of task `task`'s held starts by `by_`, whose cause, a stop or a new
entry of `task`, the step emits later. -/
def Pending (s : State) (e : Event) (A : List Applied) (task : String) (by_ : Core.Withdrawal) (st : Stepping) :
    Prop :=
  ∃ a, Ok s e A a ∧ StartMoots a st (TaskMoot a task by_)

theorem Pending.of_ok {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ok s e A st) :
    Pending s e A task by_ st :=
  ⟨st, h, StartMoots.refl _ _⟩

theorem Pending.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ok s e A st) :
    Pending s e A task by_ (mootAgentTask st task by_) :=
  ⟨st, h, startMoots_mootAgentTask st task by_⟩

theorem Pending.issue {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.issue = s.issue := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.issue.trans ha.issue

theorem Pending.owner {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.owner = s.owner := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.owner.trans ha.owner

theorem Pending.applied {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.applied = A := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.applied.trans ha.applied

theorem Pending.pull {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    PullAs st.s.pullRequest (EventPull s e) := by
  obtain ⟨a, ha, hm⟩ := h
  exact pullAs_of_eq hm.pull ha.pull

theorem Pending.lines {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    C5Frames.LinesFrom s st.s.tasks := by
  obtain ⟨a, ha, hm⟩ := h
  rw [hm.tasks]
  exact ha.lines

theorem Pending.generation {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : st.s.generation = s.generation := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.generation.trans ha.generation

theorem Pending.settings {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : st.s.attests = s.attests ∧ st.s.lingers = s.lingers := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨hm.settings.1.trans ha.settings.1, hm.settings.2.trans ha.settings.2⟩

/-- `st`'s effects are `Good` judged against a later list `F`; its owed tasks and held starts are those
of an `Ok` stepping. -/
structure OkIn (s : State) (e : Event) (F : List Effect) (st : Stepping) : Prop where
  issue : st.s.issue = s.issue
  paired : Paired s st.effects
  closes : ∀ f ∈ st.effects, f.kind = EffectClose → CloseOK s e F f
  moots : ∀ f ∈ st.effects, f.kind = EffectMoot → MootOK s e F f
  owed : ∀ o ∈ st.s.owed, o ∈ s.owed ∨ OwedBy st.effects o
  waiters : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s st.effects w

theorem Ok.okIn {st : Stepping} {F : List Effect} (h : Ok s e A st) (hF : ∀ g ∈ st.effects, g ∈ F) :
    OkIn s e F st :=
  ⟨h.issue, h.good.1, fun f hf hk => (h.good.2.1 f hf hk).mono hF, fun f hf hk => (h.good.2.2 f hf hk).mono hF,
    h.owed, h.waiters⟩

/-- A pending stepping in a step that later stops or enters its task again by its word. -/
theorem Pending.okIn {st : Stepping} {task : String} {by_ : Core.Withdrawal} {F : List Effect}
    (h : Pending s e A task by_ st) (hF : ∀ g ∈ st.effects, g ∈ F) (hc : TaskWithdrawnBy s e F task by_) :
    OkIn s e F st := by
  obtain ⟨a, ha, hm⟩ := h
  obtain ⟨l, hl, hk⟩ := hm.effects
  have haF : ∀ g ∈ a.effects, g ∈ F := fun g hg => hF g (by rw [hl]; exact List.mem_append_left _ hg)
  refine ⟨hm.issue.trans ha.issue, ?_, ?_, ?_, ?_, ?_⟩
  · rw [hl]
    exact paired_append s _ _ ha.good.1 (paired_moots fun f hf => (hk f hf).1)
  · intro f hf hc'
    rw [hl] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (ha.good.2.1 f hf hc').mono haF
    · exact absurd ((hk f hf).1.symm.trans hc') (by decide)
  · intro f hf hm'
    rw [hl] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact (ha.good.2.2 f hf hm').mono haF
    · exact taskMoot_ok ha.issue ha.generation ha.waiters haF hc (hk f hf).2
  · intro o ho
    rw [hm.owed] at ho
    rw [hl]
    exact (ha.owed o ho).imp id OwedBy.mono
  · intro w hw
    rw [hl]
    exact waiters_after ha.waiters (WaitersFrom.of_sub hm.waiters) w hw

/-- `Pending` of a stepping whose `Ok` fields are `x`'s and whose task list is `x`'s. -/
theorem pending_update {s : State} {e : Event} {A : List Applied} {task : String} {by_ : Core.Withdrawal}
    {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {implementer : String} {movedAt : Core.Time}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {openStep : StepEntry} {lostWorkers : List LostWorker} {attestationRun : Run}
    {at' : Core.Time}
    (h : Pending s e A task by_ x) :
    Pending s e A task by_ ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests,
      evidence, told, x.s.pullRequest, implementer, movedAt, x.s.tasks, runs, rows, x.s.applied, x.s.owed, lastEffect,
      outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting,
      linked, closeHeld, entries, x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand, x.s.awaitingPerson, x.s.ownState, openStep, lostWorkers, attestationRun⟩, x.effects, at'⟩ := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨a, ha, hm.issue, hm.owner, hm.applied, hm.owed, hm.tasks, hm.pull, hm.generation, hm.waiters, hm.effects,
    hm.settings⟩

/-- Each start moot of a stepping `Ok` from `a`: a held start of `a` named by `P`, whose word the event
gives. -/
theorem Ok.startMoots {a b : Stepping} {P : Core.Moot → Prop} (h : Ok s e A a) (hm : StartMoots a b P)
    (hP : ∀ f, f.kind = EffectMoot → P f.moot → StartMootOK s e b.effects f) : Ok s e A b := by
  obtain ⟨l, hl, hk⟩ := hm.effects
  refine ⟨hm.issue.trans h.issue, hm.owner.trans h.owner, hm.applied.trans h.applied, ?_, ?_, ?_,
    pullAs_of_eq hm.pull h.pull, fun w hw => ?_, hm.generation.trans h.generation,
    ⟨hm.settings.1.trans h.settings.1, hm.settings.2.trans h.settings.2⟩⟩
  · rw [hl]
    refine good_append h.good (paired_moots fun f hf => (hk f hf).1) ?_ ?_
    · intro f hf hc
      exact absurd ((hk f hf).1.symm.trans hc) (by decide)
    · intro f hf _
      exact Or.inr (Or.inl (hl ▸ hP f (hk f hf).1 (hk f hf).2))
  · intro o ho
    rw [hm.owed] at ho
    rw [hl]
    exact (h.owed o ho).imp id OwedBy.mono
  · rw [hm.tasks]; exact h.lines
  · rw [hl]
    exact waiters_after h.waiters (WaitersFrom.of_sub hm.waiters) w hw

/-- A review consumed keeps the pull request's fields `Ok` reads. -/
theorem pullAs_seenBy {pr q : PullRequest} {rv : Review} (h : PullAs pr q) : PullAs (seenBy pr rv) q := by
  unfold seenBy
  split
  · exact h
  · exact h

open Lean Elab Tactic in
/-- `first | t₁ | t₂ | …` over a list of tactics built at run time. -/
def firstOf : List (TSyntax `tactic) → TacticM Unit
  | [] => throwError "firstOf: no tactic"
  | [t] => evalTactic t
  | t :: ts => evalTactic t <|> firstOf ts

open Lean Elab Tactic Meta in
/-- One step of `Ok`, `OkP` or `OkStep` by the head of the term the goal names. -/
elab "ok_step" : tactic => do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "ok_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some `Workflow.MergeEntered || pred == some `Workflow.StandsIn || pred == some `Workflow.MovesOn ||
      pred == some `Workflow.ReturnsTo || pred == some `Workflow.InputsReturn || pred == some `Workflow.SettlesAt ||
      pred == some `Workflow.SettleOK || pred == some `Workflow.RoundIds then
    throwError "ok_step: an entry goal is the caller's: {tgt}"
  if pred == some ``Or then
    throwError "ok_step: a disjunction is the caller's: {tgt}"
  -- S3: the pull request a record update writes is the same where `Ok` reads it (`PullAs`).
  if pred == some ``Workflow.PullAs then
    evalTactic (← `(tactic| first | assumption | exact pullAs_seenBy (by assumption)))
    return
  -- A rewrite or an `apply` that fails is tried only where the goal names the function it is about: where
  -- it does not, it fails only after unfolding every task of the goal, about a second each time.
  let names (c : Name) (x : Expr) : Bool := (x.find? (·.isConstOf c)).isSome
  let hasF := names ``Workflow.forgetRunningAgent tgt
  let hasC := names ``Workflow.clearSignOff tgt
  let hasM := names ``Workflow.mootAgentTask tgt
  let hasMo := names ``Workflow.mootOwed tgt
  let hasL := names ``Workflow.leftFrom tgt
  let rwF ← `(tactic| rw [forgetRunningAgent_tasks])
  let rwC ← `(tactic| rw [clearSignOff_tasks])
  let rwM ← `(tactic| rw [mootAgentTask_tasks])
  let rwMo ← `(tactic| rw [C5Reach.mootOwed_tasks])
  let rwL ← `(tactic| rw [C5Reach.leftFrom_tasks])
  if pred == some ``Workflow.C5Frames.LinesFrom then
    firstOf ([← `(tactic| exact Ok.lines (by assumption)), ← `(tactic| apply C5Frames.lines_putTask)] ++
      (if hasC then [rwC] else []) ++ (if hasF then [rwF] else []) ++ (if hasM then [rwM] else []) ++
      (if hasMo then [rwMo] else []) ++
      (if hasL then [rwL] else []))
    return
  if pred == some ``Workflow.C5Frames.RoleNamed then
    evalTactic (← `(tactic| apply C5Frames.role_named))
    return
  if pred == some ``Workflow.C5Frames.Linked then
    let u := tgt.appArg!
    let forIn ← `(tactic| apply C5Frames.linked_forIn)
    firstOf ([← `(tactic| assumption),
        ← `(tactic| exact C5Frames.linked_getD (Ok.lines (by assumption)) _),
        ← `(tactic| exact C5Frames.linked_of_fields (C5Frames.linked_getD (Ok.lines (by assumption)) _) rfl rfl),
        ← `(tactic| exact C5Frames.linked_of_fields (by assumption) rfl rfl)] ++
      (if names ``ForIn.forIn u then [forIn] else []) ++
      (if hasC then [rwC] else []) ++ (if hasF then [rwF] else []) ++ (if hasMo then [rwMo] else []) ++
      (if hasL then [rwL] else []) ++
      [← `(tactic| split)])
    return
  if pred == some ``And then
    evalTactic (← `(tactic| first | exact ⟨trivial, trivial⟩ | exact ⟨rfl, rfl⟩))
    return
  if pred == some ``Eq then
    evalTactic (← `(tactic| rfl))
    return
  let x := tgt.appArg!.consumeMData
  if pred == some ``Workflow.Pending then
    let env ← getEnv
    let t ← (if x.isFVar then `(tactic| first | assumption | apply Pending.of_ok)
      else if x.isAppOfArity ``Workflow.mootAgentTask 3 then `(tactic| apply Pending.mootAgentTask)
      else if x.isAppOf ``Workflow.Stepping.mk then `(tactic| apply pending_update)
      else if x.isLet then `(tactic| dsimp only)
      else if x.isAppOf ``ite || x.isAppOf ``dite || isMatcherCore env (x.getAppFn.constName?.getD .anonymous)
        then `(tactic| split)
      else `(tactic| apply Pending.of_ok) : TacticM (TSyntax `tactic))
    evalTactic t
    return
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptOk then
    evalTactic (← `(tactic| first | exact optOk_none | apply optOk_forIn))
    return
  if pred == some ``Workflow.OkStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply okStepM_done_var; assumption | apply okStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply okStepM_yield_var; assumption | apply okStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptOkStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optOkStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optOkStep_yield_none | apply optOkStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.Ok then `(tactic| first | apply ok_ite | split)
      else if pred == some ``Workflow.OkP then `(tactic| first | apply okP_ite | split)
      else if pred == some ``Workflow.OkStep then `(tactic| first | apply okStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.OkP then `(tactic| first | apply okP_bind | apply okP_bind_early)
        else if pred == some ``Workflow.OkStep then `(tactic| apply okStep_bind)
        else `(tactic| first | apply ok_bind | apply ok_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ok_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ok_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.OkP then `(tactic| apply okP_run) else `(tactic| apply ok_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.OkStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply okStep_yield)
          | _ => `(tactic| apply okStep_done)
        else if pred == some ``Workflow.OkP then
          if x.appArg!.isFVar then `(tactic| (apply optOk_some <;> assumption)) else `(tactic| apply okP_pure)
        else `(tactic| apply ok_pure)
      else if c == ``Prod.mk then `(tactic| apply okP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| (apply ok_emit'; rotate_left; rfl))
        | some c' =>
          let name := Name.str `Workflow.Ok c'.componentsRev.head!.toString
          unless env.contains name do throwError "ok_step: no lemma {name}"
          let lemma := mkIdent name
          `(tactic| apply $lemma)
        | none => throwError "ok_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply ok_write)
      else if c == ``Workflow.owe then `(tactic| (refine ok_owe ?_ ?_ rfl; rotate_left; first | exact Or.inl rfl | exact Or.inr rfl))
      else do
        -- A goal that is no step of the copy names no `Ok` lemma: fail, rather than elaborate an unknown name.
        let name := Name.str `Workflow.Ok c.componentsRev.head!.toString
        unless env.contains name do throwError "ok_step: no lemma {name}"
        let lemma := mkIdent name
        `(tactic| apply $lemma)
    | none => throwError "ok_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! The tactics the proofs below run. A command that defines a tactic waits until every proof before it is done,
so they all come before the first proof that uses one. `ok_step2` names lemmas proved below, so it reads them
where it runs (`hygiene false`). -/

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- `ok_step`, and the three places the copy withdraws owed tasks or rewrites an emitted owe. -/
elab "ok_step2" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.isForall || tgt.isApp do throwError "ok_step2: no step for the goal {tgt}"
  let x := if tgt.isForall then tgt else tgt.appArg!.consumeMData
  if x.isAppOfArity ``Workflow.owe 3 then
    let mid := x.getArg! 0
    -- A reviewer's entry decides its `linked` update inside the owe's stepping: split it first.
    if mid.isAppOf ``ite then
      evalTactic (← `(tactic| split))
      return
    if mid.isAppOfArity ``Workflow.Stepping.mk 3 then
      -- The effects of `mid`, through the record updates a reviewer's entry stacks on the withdrawal (`runs`, then
      -- `linked`): the projection of `mootOwed`'s stepping, possibly through one or two `Stepping.mk`.
      let effectsOf : Expr → Option Expr := fun e => match e with
        | .proj ``Workflow.Stepping 1 z => some z
        | .app (.const ``Workflow.Stepping.effects _) z => some z
        | _ => none
      let effects := mid.getArg! 1
      let pre? := (effectsOf effects).bind fun z =>
        if z.isAppOfArity ``Workflow.Stepping.mk 3 then
          (effectsOf (z.getArg! 1)).bind fun z' =>
            if z'.isAppOfArity ``Workflow.Stepping.mk 3 then effectsOf (z'.getArg! 1) else some z'
        else some z
      if let some pre := pre? then
        if pre.isAppOfArity ``Workflow.mootOwed 3 then
          let source ← Lean.Elab.Term.exprToSyntax (pre.getArg! 0)
          let predicate ← Lean.Elab.Term.exprToSyntax (pre.getArg! 1)
          evalTactic (← `(tactic| refine (ok_moot_owe_frame (st := $source) (m := $predicate) ?_
            (fun o hmo => by
              simp only [Bool.and_eq_true, beq_iff_eq] at hmo
              exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) rfl (by assumption) ?_
            rfl rfl rfl rfl rfl rfl
            (by simp only [mootOwed_eq]) (by simp only [mootOwed_eq]) (by simp only [mootOwed_eq])
            (by simp only [mootOwed_eq]) (by simp only [mootOwed_eq, and_self]))))
          return
  if x.isAppOfArity ``Workflow.owe 3 && (x.getArg! 0).isAppOf ``Workflow.mootOwed then
    evalTactic (← `(tactic| (refine ok_moot_owe ?_ (fun o hmo => by
      simp only [Bool.and_eq_true, beq_iff_eq] at hmo
      exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) rfl (by assumption) ?_)))
    return
  if x.isAppOfArity ``Workflow.takeMerge 5 && (x.getArg! 0).isAppOf ``Workflow.mootOwed then
    evalTactic (← `(tactic| (refine (ok_moot_takeMerge ?_ ?_ rfl
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (fun o hmo => by
        simp only [Bool.and_eq_true, beq_iff_eq] at hmo
        exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) (by assumption)))))
    return
  if x.isAppOfArity ``Workflow.waitAgent 5 && (x.getArg! 0).isAppOf ``Workflow.mootOwed then
    evalTactic (← `(tactic| (refine ok_moot_waitAgent ?_ ?_ (fun o hmo => by
      simp only [Bool.and_eq_true, beq_iff_eq] at hmo
      exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) ?_ ?_ (Keeps.refl _))))
    return
  if x.isAppOfArity ``Workflow.mootOwed 3 then
    if (x.getArg! 2).isConstOf ``Core.NoLongerWanted then
      evalTactic (← `(tactic| refine ok_moot_left ?_ ?_))
      return
    let taskName := mkIdent `t
    evalTactic (← `(tactic| refine (ok_moot_mergeBase (t := $taskName) ?_ ?_
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (by simp_all only [Bool.and_eq_true, beq_iff_eq, mootOwed_eq])
      (fun o hmo => by
        simp only [Bool.and_eq_true, beq_iff_eq] at hmo
        exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩) (by assumption))))
    return
  if x.isAppOfArity ``Workflow.Stepping.mk 3 && (x.getArg! 1).isAppOf ``Workflow.oweFailedFrom then
    evalTactic (← `(tactic| apply ok_oweFailedFrom))
    return
  evalTactic (← `(tactic| ok_step))

open Lean Elab Tactic Meta in
elab "ok_entry_step" : tactic => do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  unless tgt.isForall || tgt.isApp do throwError "ok_entry_step: no step for the goal {tgt}"
  let x := if tgt.isForall then tgt else tgt.appArg!.consumeMData
  if x.isAppOf ``ite then
    evalTactic (← `(tactic| split))
  else
    evalTactic (← `(tactic| ok_step2))

open Lean Elab Tactic Meta in
/-- Names `pre` the stepping an entry's withdrawal (`mootOwed`) reads, with `hpre` its definition, so
the branches of the entry do not copy it. -/
elab "gen_pre" : tactic => withMainContext do
  let tgt ← instantiateMVars (← getMainTarget)
  let some app := tgt.find? (fun x => x.isAppOfArity ``Workflow.mootOwed 3 && !(x.getArg! 0).isFVar)
    | throwError "gen_pre: no withdrawal of a computed stepping"
  let a ← Lean.Elab.Term.exprToSyntax (app.getArg! 0)
  let pre := mkIdent `pre
  let hpre := mkIdent `hpre
  evalTactic (← `(tactic| generalize $hpre:ident : $a = $pre:ident))

set_option hygiene false in
/-- A pass of `agentAvailable`'s reconciling loop, from `hb : ReconcileInv s e b`: a stale held start of
the input is mooted by its word, at the agent-available fact `hrec'`. -/
macro "reconcile_pass" : tactic => `(tactic| (
  obtain ⟨hbo, hbw, hbt, hba⟩ := hb
  split
  · next hep =>
    split
    · next hc =>
      have hep' : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by simpa using hep
      have hinv := invalidAgentWait_congr hbo.generation hbt hba (b.1.s.agentWaiters.getD b.2 default)
      have hne : invalidAgentWait s (b.1.s.agentWaiters.getD b.2 default) ≠ "" := by
        rw [← hinv]; simpa using hc
      have hsm := (StartMoots.refl b.1 (fun _ => True)).mootAgentWait b.2
        (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)) trivial
      refine ⟨Ok.mootAgentWait hbo ⟨_, ⟨hep', Or.inl (hbw _ (waiter_mem hep')), rfl, by rw [hbo.issue]; rfl⟩,
        Or.inl ⟨hrec'.1, hrec'.2, by rw [hinv, staleWait_eq]; exact ⟨hne, rfl⟩⟩⟩,
        fun x hx => hbw x (hsm.waiters x hx), hsm.tasks.trans hbt, ?_⟩
      simp only [mootAgentWait, emit_eq, removeAgentWait]
      exact hba
    · exact ⟨hbo, hbw, hbt, hba⟩
  · exact ⟨hbo, hbw, hbt, hba⟩))

/-- An `if` equal to a value, as a hypothesis: each branch, with its condition, proves the goal. `apply` fails on a
goal whose hypothesis is no `if`. -/
theorem ite_eq_imp {α : Type} {P : Prop} {inst : Decidable P} {a b c : α} {Q : Prop} (h1 : P → a = c → Q)
    (h2 : ¬ P → b = c → Q) : @ite α P inst a b = c → Q := by
  intro h
  split at h
  · exact h1 ‹P› h
  · exact h2 ‹¬ P› h

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hb : StartInv s e b`: a held start whose agent is
free ends `started` at an event that can start it (`hstart`), and its task is held or entered at the
start's place; since S3 a stale step's held start is entered at its own place, its task kept (`rerunWaits`). -/
macro "start_pass" : tactic => `(tactic| (
  obtain ⟨hb, hbw⟩ := hb
  split
  · exact ⟨hb, hbw⟩
  · rename_i hc
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hc
    obtain ⟨⟨⟨⟨h1, -⟩, h3⟩, h4⟩, -⟩ := hc
    have hep : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by simpa using h1
    have hwin : b.1.s.agentWaiters.getD b.2 default ∈ s.agentWaiters := hbw _ (waiter_mem hep)
    obtain ⟨w', hn, hs⟩ := open_names (fun g hg => hg) hep ((hb.waiters _ (waiter_mem hep)).resolve_left hep)
    have hn' : NamesStart s b.1.effects (b.1.s.agentWaiters.getD b.2 default).episode
        (agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) w' :=
      ⟨hn.1, hn.2.1, hn.2.2.1, by rw [hb.issue]; exact hn.2.2.2⟩
    have hst : StartsAt s e w'.episode (agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) :=
      hs.1 ▸ hstart _ _ hep h4
    have h3' : invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" := by simpa using h3
    have hfound := invalidAgentWait_found h3'
    obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hfound
    have hstw : StartsAt s e w'.episode
        (agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) := hst
    have hev : (e.kind = EventAgentAvailable ∨ e.kind = EventWorkPoint ∧ e.point.kind = "start") := by
      rcases hst with ⟨hk, -⟩ | ⟨hk, hp, -⟩
      · exact Or.inl hk
      · exact Or.inr ⟨hk, hp⟩
    have hXw : ∀ (f : Effect) (i : Nat), ∀ x ∈ (removeAgentWait (emit b.1 f).2 i).s.agentWaiters,
        x ∈ s.agentWaiters := fun _ _ x hx =>
      hbw x ((List.mem_append.mp hx).elim List.mem_of_mem_take List.mem_of_mem_drop)
    dsimp only [Id.run, ForInStep.value]
    split
    all_goals rename_i b' heq
    -- The loop body's `if`s (`rerun`, then the held start's `holds`) split by `ite_eq_imp`, not `split at`, whose simp
    -- does not split `holds` in this body.
    all_goals repeat' (revert heq; apply ite_eq_imp <;> intro hcond heq)
    all_goals (try cases heq)
    all_goals first
      | -- S3 (point 3): the stale step's held start, entered at its own place; its task kept.
        (have hr : rerunWaits (b.1.s.tasks.getD (taskIndex b.1.s.tasks
            (b.1.s.agentWaiters.getD b.2 default).task).1 default) (b.1.s.agentWaiters.getD b.2 default).place = true :=
          by assumption
         refine ⟨ok_write (Ok.enterReady (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
           (C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines _) rfl rfl) ?_ ?_) hb.lines id, ?_⟩
         · simp only [hr, ↓reduceIte] <;> rfl
         · intro _
           exact Or.inr (Or.inr (Or.inl ⟨hev, _, hwin, hep, hid.symm, rfl⟩))
         · intro x hx
           rw [enterReady_agentWaiters] at hx
           exact hXw _ _ x hx)
      | (have hnr : ¬ rerunWaits (b.1.s.tasks.getD (taskIndex b.1.s.tasks
            (b.1.s.agentWaiters.getD b.2 default).task).1 default) (b.1.s.agentWaiters.getD b.2 default).place = true :=
          by assumption
         have hplace := invalidAgentWait_at h3' (Bool.eq_false_iff.mpr hnr)
         have hlink : C5Frames.Linked s { b.1.s.tasks.getD (taskIndex b.1.s.tasks
             (b.1.s.agentWaiters.getD b.2 default).task).1 default with wait := "" } :=
           C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines _) rfl rfl
         first
           | -- The held start's `holds`: its retro holds the task (no guard: `holdsStart`'s result is the goal's).
             (constructor
              · try dsimp only
                refine Ok.rememberHeldRetroAgent (Ok.holdsStart ?_ hlink)
                exact ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
                  (C5Frames.lines_putTask hb.lines hlink)
              · intro x hx
                try dsimp only at hx
                rw [rememberHeldRetroAgent_agentWaiters, holdsStart_agentWaiters] at hx
                exact hXw _ _ x hx)
           | (have hf := hcond
              have hmap : (b.1.s.tasks.set (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1
                  { b.1.s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1 default with
                    wait := "" }).map (·.id) = b.1.s.tasks.map (·.id) := C5Frames.map_id_set rfl
              obtain ⟨hi, hl, ha⟩ := holdsStart_task (hf := Bool.eq_false_iff.mpr hf)
                (ti := (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1)
                (by
                  show (taskIndex (b.1.s.tasks.set _ _) _).1 = _
                  rw [C5Frames.taskIndex_ids hmap]
                  exact congrArg (fun x => (taskIndex b.1.s.tasks x).1) hid)
                (by
                  show ((b.1.s.tasks.set _ _).getD _ default).id = _ ∧
                    ((b.1.s.tasks.set _ _).getD _ default).line = _ ∧ ((b.1.s.tasks.set _ _).getD _ default).«at» = _
                  rw [C5Frames.getD_set_self hlt]
                  exact ⟨rfl, rfl, rfl⟩)
              constructor
              · try dsimp only
                refine Ok.enterReady (Ok.holdsStart ?_ hlink) ?_ ?_ ?_
                · exact ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
                    (C5Frames.lines_putTask hb.lines hlink)
                · exact C5Frames.linked_getD (Ok.holdsStart (ok_update (Ok.removeAgentWait
                    (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩)) (C5Frames.lines_putTask hb.lines hlink)) hlink).lines _
                · simp only [hnr, Bool.false_eq_true, ↓reduceIte, stepAt, hl, ha]
                · unfold MergeEntered
                  intro _
                  rw [hi, ha]
                  dsimp only
                  rw [hid, hplace]
                  exact Or.inr (Or.inr (Or.inl ⟨hev, _, hwin, hep, rfl, rfl⟩))
              · intro x hx
                try dsimp only at hx
                rw [enterReady_agentWaiters, holdsStart_agentWaiters] at hx
                exact hXw _ _ x hx))))

theorem Ok.tellPullRequestAtAnotherHead {s : State} {e : Event} {A : List Applied} {st : Stepping} {t : Task}
    {row : Row} {pr : PullRequest} (h : Ok s e A st) : Ok s e A (tellPullRequestAtAnotherHead st t row pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' ok_step

theorem Ok.tellInputHead {s : State} {e : Event} {A : List Applied} {st : Stepping} {input source verdict head : String}
    (h : Ok s e A st) : Ok s e A (tellInputHead st input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' ok_step

theorem Ok.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ok s e A st) :
    Ok s e A (queueAttestationRead st s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' ok_step

theorem Ok.readForward {st : Stepping} {t : Task} {head : String} (h : Ok s e A st) :
    Ok s e A (readForward st t head) := by
  ok_unfold [Workflow.readForward]
  repeat' ok_step

theorem Ok.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Ok s e A st) :
    Ok s e A (keepAttestations st ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' ok_step

theorem Ok.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ok s e A st) :
    Ok s e A (tellLateReview st ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' ok_step

theorem Ok.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ok s e A st) :
    Ok s e A (mergerCompleted st r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' ok_step

theorem Ok.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ok s e A st)
    (ht : C5Frames.Linked s t) : Ok s e A (holdRetro st ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' ok_step

theorem Ok.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    {reason : String} (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (awaitChildren st ti t mb c n reason) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ok_step

theorem Ok.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (holdsStart st t mb c n reason).2 := by
  show OkP s e A _
  ok_unfold [Workflow.holdsStart]
  repeat' ok_step

theorem Ok.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Ok s e A st) :
    Ok s e A (tellStuckMergeState st t row r by_) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ok_step
  all_goals first
    | exact h.lines
    | (split <;> simpa [emit] using h.lines)

theorem Ok.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String} {prompt : Bool}
    {words : String → String → String} (h : Ok s e A st) :
    Ok s e A (tellReviewerOnce st t row other kind prompt words) := by
  by_cases hp : prompt = true
  all_goals ok_unfold [Workflow.tellReviewerOnce, hp, eq_self_iff_true]
  all_goals repeat' ok_step

theorem Ok.tellClarification {st : Stepping} {t : Task} {row : Row} {inputs : List String} (h : Ok s e A st) :
    Ok s e A (tellClarification st t row inputs) := by
  ok_unfold [Workflow.tellClarification]
  repeat' ok_step

/-- A task with no line stands at no round: no step of its line stands at its place. -/
theorem roundStands_nil {t : Task} (h : t.line = []) : roundStands t = false := by
  have hs : standing t ≠ Reviewing ∧ standing t ≠ Merging := by
    unfold standing stepAt
    simp only [h, List.getD_nil, List.length_nil]
    constructor <;> (repeat' split) <;> decide
  simp [roundStands, reviewRerun, hs.1, hs.2]

/-- The round effect (`EffectRound`, quiet), which names no work limit (the owner's ask d5dc55fd), its id the task's
round (INFRA-6532 spec R7 revised 2026-12-19); the round opens only for a task whose round stands, so with a line. -/
theorem Ok.openRound {st : Stepping} {ti : Nat} (h : Ok s e A st) :
    Ok s e A (openRound st ti) := by
  have hlink : ∀ x : Int64, roundStands (st.s.tasks.getD ti default) = true →
      C5Frames.Linked s { st.s.tasks.getD ti default with round := x } := fun x hs => by
    rcases C5Frames.linked_getD h.lines ti with ⟨hl, -, -⟩ | ⟨original, ho, hi, hl, hrr⟩
    · rw [roundStands_nil hl] at hs
      exact absurd hs (by decide)
    · exact Or.inr ⟨original, ho, hi, hl, hrr⟩
  ok_unfold [Workflow.openRound]
  split
  · rename_i hg
    have hs : roundStands (st.s.tasks.getD ti default) = true := by
      simp only [Bool.and_eq_true, Bool.not_eq_true'] at hg
      exact hg.1.2
    repeat' ok_step
    all_goals first | exact hlink _ hs | exact h.lines
  · exact h

/-- N2: a stuck round is told once for each head and cause, by a mark on the decision it is stuck on. -/
theorem Ok.stuckRound {st : Stepping} {t : Task} {row : Row} {r : Round} {by_ : String} (h : Ok s e A st) :
    Ok s e A (stuckRound st t row r by_) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ok_step
  all_goals first
    | exact h.lines
    | (split <;> simpa [emit] using h.lines)

/-- The round's answer that moves no task: the round opens at the reviewer's completion (`roundOpens`, LEGION
2026-12-17 23:07Z). -/
theorem Ok.roundOpens {st : Stepping} {ti : Nat} {by_ : String} (h : Ok s e A st) :
    Ok s e A (roundOpens st ti by_) := by
  unfold Workflow.roundOpens
  split
  · exact Ok.openRound h
  · exact h

theorem Ok.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} {by_ : String} (h : Ok s e A st) :
    Ok s e A (tellRejection st t row other by_) := by
  unfold Workflow.tellRejection
  split
  · split
    · split
      · exact Ok.tellClarification h
      · exact h
    · exact Ok.tellReviewerOnce h
  · exact h

theorem Ok.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ok s e A st) :
    Ok s e A (approveAttestation st t row).2 := by
  show OkP s e A _
  ok_unfold [Workflow.approveAttestation]
  repeat' ok_step

theorem Ok.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ok s e A st) :
    Ok s e A (rejectedAttestation st t row).2 := by
  show OkP s e A _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' ok_step

theorem Ok.finishPass {st : Stepping} (h : Ok s e A st) : Ok s e A (finishPass st) := by
  ok_unfold [Workflow.finishPass]
  repeat' ok_step
  all_goals first
    | exact (Ok.queueAttestationRead (by assumption)).lines
    | exact C5Frames.linked_of_fields
        (C5Frames.linked_getD (Ok.queueAttestationRead (by assumption)).lines _) rfl rfl

theorem Ok.finishRounds {st : Stepping} : ∀ {n : Nat}, Ok s e A st → Ok s e A (finishRounds n st)
  | 0, h => h
  | n + 1, h => by
    unfold Workflow.finishRounds
    have h1 := Ok.finishPass h
    dsimp only
    split
    · exact h1
    · exact Ok.finishRounds h1

theorem Ok.finishAttested {st : Stepping} (h : Ok s e A st) : Ok s e A (finishAttested st) := Ok.finishRounds h

theorem Ok.mergeAttested {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (mergeAttested st ti).2 := by
  show OkP s e A _
  ok_unfold [Workflow.mergeAttested]
  repeat' ok_step

attribute [local irreducible] finishAttested mergeAttested

/-! ## Withdrawals and the effect that answers for them -/

/-- What answers for the moot of `o` by `by_`: an effect of `tail`, a reset's withdrawal of a start at a place of its
task's reruns (`RerunOweSuperseded`), or, no longer wanted, the move of `o`'s task off `o`'s place (`LeaveCause`). -/
def Answered (s : State) (e : Event) (by_ : Core.Withdrawal) (tail : List Effect) (o : Owed) : Prop :=
  by_ = Core.EntrySuperseded ∧
      ((∃ g ∈ tail, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧
          g.owe.place = o.place ∧ g.owe.role = o.role ∧ MergeEntered s e o.task o.place ∧
          C5Frames.RoleNamed s o.task o.place o.role ∨
        g.kind = EffectJoin ∧ g.join.task = o.task ∧ C5Frames.JoinedByEvent s e o.task) ∨
        MergeTakeCause s tail o ∧ MergeEntered s e o.task o.place ∨
        MergeBaseCause s e o ∧ MergeEntered s e o.task o.place ∨
        AttestWaitCause s e o ∨
        RerunOweSuperseded s e o) ∨
    by_ = Core.RunEnd ∧ RunEnded e tail o ∨
    by_ = Core.NoLongerWanted ∧ LeaveCause s e o

theorem paired_of_moots {st : Stepping} {by_ : Core.Withdrawal} {L : Core.EffectID} {l : List Owed} {tail : List Effect}
    (h : Paired s tail) : Paired s (emitted (mootOf st.s.issue by_) L l ++ tail) := by
  induction l generalizing L with
  | nil => exact h
  | cons o l ih =>
    simp only [emitted, List.cons_append]
    exact paired_cons_plain (by simp only [mootOf]; decide)
      (expects_none (by simp only [mootOf]; decide) (by simp only [mootOf]; decide))
      ih

/-- A step that withdraws the owed tasks `m` matches by `by_`, then emits `tail`, which answers for each,
owes nothing but what it opens, closes nothing, and moots only as `MootOK` in the whole list. -/
theorem ok_of_block_in {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    (h : (∀ g ∈ st.effects, g ∈ st'.effects) → OkIn s e st'.effects st)
    (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hc : ∀ f ∈ tail, f.kind ≠ EffectClose)
    (hmt : (∀ g ∈ st.effects, g ∈ st'.effects) → (∀ g ∈ tail, g ∈ st'.effects) →
      ∀ f ∈ tail, f.kind = EffectMoot → MootOK s e st'.effects f)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : PullAs st'.s.pullRequest (EventPull s e))
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) : Ok s e A st' := by
  have hE : ∀ g ∈ st.effects, g ∈ st'.effects := fun g hg => by rw [heff]; exact List.mem_append_left _ hg
  have hT : ∀ g ∈ tail, g ∈ st'.effects := fun g hg => by
    rw [heff]; exact List.mem_append_right _ (List.mem_append_right _ hg)
  have h := h hE
  refine ⟨hi, ho, ha, ⟨?_, ?_, ?_⟩, ?_, hlines, hpull, fun w hw' => ?_, hgen, hset⟩
  · rw [heff]
    exact paired_append s _ _ h.paired (paired_of_moots hp)
  · intro f hf hk
    have hf' := hf
    rw [heff] at hf'
    rcases List.mem_append.mp hf' with hf' | hf'
    · exact h.closes f hf' hk
    rcases List.mem_append.mp hf' with hf' | hf'
    · exact absurd ((mem_emitted_moot hf').1.symm.trans hk) (by decide)
    · exact absurd hk (hc f hf')
  · intro f hf hk
    have hf' := hf
    rw [heff] at hf'
    rcases List.mem_append.mp hf' with hf' | hf'
    · exact h.moots f hf' hk
    rcases List.mem_append.mp hf' with hf' | hf'
    · obtain ⟨o, ho', hfo⟩ := mem_emitted hf'
      obtain ⟨hol, hmo⟩ := List.mem_filter.mp ho'
      have hfm : f.moot = (mootOf st.s.issue by_ o).moot := by rw [hfo]
      refine Or.inl ⟨o, (h.owed o hol).imp id fun ⟨g, hg, r⟩ => ⟨g, hE g hg, r⟩, ?_, ?_⟩
      · rw [hfm]
        simp only [mootOf, h.issue]
      · have hby : f.moot.by_ = by_ := by rw [hfm]; rfl
        rw [hby]
        rcases hw o hol hmo with ⟨h1, hcauses⟩ | ⟨h1, hev, hent, g, hg, hr⟩ | hl
        · refine Or.inl ⟨h1, ?_⟩
          rcases hcauses with ⟨g, hg, hr⟩ | ⟨⟨⟨g, hg, hr⟩, hmg⟩, hen⟩ | hb
          · exact Or.inl ⟨g, hT g hg, hr⟩
          · exact Or.inr (Or.inl ⟨⟨⟨g, hT g hg, hr⟩, hmg⟩, hen⟩)
          · exact Or.inr (Or.inr hb)
        · exact Or.inr (Or.inl ⟨h1, hev, hent, g, hT g hg, hr⟩)
        · exact Or.inr (Or.inr hl)
    · exact hmt hE hT f hf' hk
  · intro o hoo
    rcases howed o hoo with hoo | ⟨g, hg, hr⟩
    · exact (h.owed o hoo).imp id fun ⟨g, hg, r⟩ => ⟨g, hE g hg, r⟩
    · exact Or.inr ⟨g, hT g hg, hr⟩
  · rw [heff]
    exact waiters_after h.waiters (hwait.mono fun g hg => List.mem_append_right _ hg) w hw'

/-- `ok_of_block_in` from an `Ok` stepping, for a tail that closes and moots nothing. -/
theorem ok_of_block {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    (h : Ok s e A st) (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hk : ∀ f ∈ tail, f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : PullAs st'.s.pullRequest (EventPull s e))
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation := by ok_gen)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers := by ok_set) :
    Ok s e A st' :=
  ok_of_block_in (fun hF => h.okIn hF) hi ho ha heff howed hp
    (fun f hf => (hk f hf).1) (fun _ _ f hf hm => absurd hm (hk f hf).2) hw hlines hpull hwait hgen hset

/-- `ok_of_block` from a pending stepping whose task the block stops or enters again by its word. -/
theorem ok_of_pending {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    {task : String} {word : Core.Withdrawal}
    (h : Pending s e A task word st) (hcause : TaskWithdrawnBy s e tail task word)
    (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hk : ∀ f ∈ tail, f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : PullAs st'.s.pullRequest (EventPull s e))
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) :
    Ok s e A st' :=
  ok_of_block_in (fun hF => h.okIn hF (hcause.mono fun g hg => by
      rw [heff]; exact List.mem_append_right _ (List.mem_append_right _ hg))) hi ho ha heff howed hp
    (fun f hf => (hk f hf).1) (fun _ _ f hf hm => absurd hm (hk f hf).2) hw hlines hpull hwait hgen hset

/-- The attestation wait of `t` at its place: the owed tasks of its place and role are withdrawn, at an event that
runs the attestation passes (`AttestWaitCause`). -/
theorem ok_moot_attestWait {st : Stepping} {t : Task} {m : Owed → Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hev : MergeEntered s e t.id (t.«at» + 1))
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) :
    Ok s e A (mootOwed st m Core.EntrySuperseded) := by
  refine ok_of_block (m := m) (by_ := Core.EntrySuperseded) (tail := []) h ?_ ?_ ?_ ?_ ?_ trivial (by simp) ?_ ?_ ?_ ?_
    (by simpa only [mootOwed_eq] using h.generation) (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · intro o _ hmo
    obtain ⟨hid, hp, hr⟩ := hm o hmo
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inl ⟨?_, ?_⟩)))⟩
    · rw [hid, hp]; exact hev
    · rw [hid, hp, hr]
      exact C5Frames.role_named ht t.«at»
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull
  · exact WaitersFrom.of_eq (by simp only [mootOwed_eq])

/-- `waitAttestation` at an event that runs the attestation passes: the attestation wait's withdrawal, the task's
occupant forgotten, and the task waiting. -/
theorem Ok.waitAttestation {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (waitAttestation st ti) := by
  have hm : Ok s e A (mootOwed st (waitMatch (st.s.tasks.getD ti default)) Core.EntrySuperseded) :=
    ok_moot_attestWait h (C5Frames.linked_getD h.lines ti) hev (fun o hmo => by
      simp only [waitMatch, Bool.and_eq_true, beq_iff_eq] at hmo
      exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩)
  have hput : ∀ q : Stepping, Ok s e A q → q.s.tasks = st.s.tasks →
      Ok s e A { Workflow.forgetRunningAgent q (st.s.tasks.getD ti default).id with
        s.tasks := putTask (Workflow.forgetRunningAgent q (st.s.tasks.getD ti default).id).s.tasks ti
          { st.s.tasks.getD ti default with wait := WaitAttestation } } := by
    intro q hq hqt
    have hf := Ok.forgetRunningAgent (task := (st.s.tasks.getD ti default).id) hq
    have hft : (Workflow.forgetRunningAgent q (st.s.tasks.getD ti default).id).s.tasks = st.s.tasks := by
      rw [SettleFrame.forgetRunningAgent_tasks, hqt]
    refine ok_update hf ?_
    rw [hft]
    exact C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl)
  unfold Workflow.waitAttestation
  dsimp only
  split
  · exact hput _ hm (SettleFrame.mootOwed_tasks _ _ _)
  · exact h

/-- The task the merge's gate reads stays the task the pass recorded: the same id and place. -/
theorem gate_entered {st : Stepping} {ti : Nat} {x : Task}
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1))
    (hxid : x.id = (st.s.tasks.getD ti default).id) (hxat : x.«at» = (st.s.tasks.getD ti default).«at») :
    MergeEntered s e
      ((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).id
      (((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).«at» + 1) := by
  have hP : ((putTask st.s.tasks ti x).getD ti default).id = (st.s.tasks.getD ti default).id ∧
      ((putTask st.s.tasks ti x).getD ti default).«at» = (st.s.tasks.getD ti default).«at» := by
    by_cases hi : ti < st.s.tasks.length
    · unfold putTask; rw [SettleFrame.getD_set_self hi]; exact ⟨hxid, hxat⟩
    · have hl : putTask st.s.tasks ti x = st.s.tasks := by
        unfold putTask; exact List.set_eq_of_length_le (by omega)
      rw [hl]; exact ⟨rfl, rfl⟩
  have hW := SettleFrame.whole_mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti
  have key : ((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).id =
        (st.s.tasks.getD ti default).id ∧
      ((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).«at» =
        (st.s.tasks.getD ti default).«at» := by
    rcases hW.2 ti with h | ⟨_, h⟩ <;> rw [h] <;> exact hP
  rw [key.1, key.2]
  exact hev

set_option maxHeartbeats 1000000 in
theorem Ok.passAttested {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (passAttested st ti).2 := by
  have hM : ∀ (X : Task) (j : Nat), X.id = (st.s.tasks.getD ti default).id →
      X.line = (st.s.tasks.getD ti default).line → X.reruns = (st.s.tasks.getD ti default).reruns →
      X.round = (st.s.tasks.getD ti default).round → X.pullState = (st.s.tasks.getD ti default).pullState →
      X.pullMergedIntoIssueBase = (st.s.tasks.getD ti default).pullMergedIntoIssueBase →
      Ok s e A (Workflow.mergeAttested { st with s.tasks := putTask st.s.tasks ti X } j).2 :=
    fun X j hid hl hr hrd hps hpm =>
    Ok.mergeAttested (ok_update h (C5Frames.lines_putTask h.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) hid hl (Or.inl hr) (Or.inl hrd) hps hpm)))
  show OkP s e A _
  ok_unfold [Workflow.passAttested]
  repeat' ok_step
  all_goals first
    | (refine gate_entered hev ?_ ?_ <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))
    | (refine (hM _ _ ?_ ?_ ?_ ?_ ?_ ?_).lines <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
    | (refine C5Frames.linked_of_fields (C5Frames.linked_getD ?_ _) rfl rfl
       refine (hM _ _ ?_ ?_ ?_ ?_ ?_ ?_).lines <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))

theorem mem_put {α : Type} [Inhabited α] {l : List α} {v x : α} {cmp : α → α → Ordering}
    (h : x ∈ put l v cmp) : x ∈ l ∨ x = v := by
  unfold put at h
  dsimp only at h
  split at h
  · exact List.mem_or_eq_of_mem_set h
  · simp only [List.mem_append, List.mem_cons] at h
    rcases h with h | h | h
    · exact Or.inl (List.mem_of_mem_take h)
    · exact Or.inr h
    · exact Or.inl (List.mem_of_mem_drop h)

/-- An entry whose agent is busy: the owed tasks of its place and role are withdrawn, the task's other
held starts are withdrawn, and `await_agent` holds its start, with its `Open`. `q` is the withdrawal's stepping,
or one that keeps every field `Ok` reads of it (`AwaitAgent` forgets the task's running agent between them);
`hent` is the event's entry of the task at its place, which the withdrawal's cause names. -/
theorem ok_moot_waitAgent {st q : Stepping} {m : Owed → Bool} {t : Task} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = step.role)
    (hent : MergeEntered s e t.id t.«at») (hrole : C5Frames.RoleNamed s t.id t.«at» step.role)
    (hq : Keeps (mootOwed st m Core.EntrySuperseded) q) :
    Ok s e A (waitAgent q t step start since) := by
  have hsm := startMoots_mootAgentTask q t.id Core.EntrySuperseded
  generalize hmid : mootAgentTask q t.id Core.EntrySuperseded = mid at hsm
  obtain ⟨l, hl, hlk⟩ := hsm.effects
  have hmidi : mid.s.issue = s.issue := by rw [hsm.issue, hq.issue, mootOwed_eq]; exact h.issue
  have hmido : mid.s.owner = s.owner := by rw [hsm.owner, hq.owner, mootOwed_eq]; exact h.owner
  have hqe : q.effects = st.effects ++ emitted (mootOf st.s.issue Core.EntrySuperseded) st.s.lastEffect
      (st.s.owed.filter m) := by rw [hq.effects, mootOwed_eq]
  have hqw : ∀ w ∈ q.s.agentWaiters, w.episode = 0 ∨ StartOpen s (st.effects ++ []) w :=
    waiters_after h.waiters (by simpa only [mootOwed_eq] using hq.waiters)
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  let o : Owe := { (default : Owe) with
    claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
    movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed,
    fresh := start.fresh }
  let held : Effect := { (default : Effect) with
    id := mid.s.lastEffect + 1, kind := EffectAwaitAgent, owe := o,
    agentWait := { generation := mid.s.generation, since := since, agent := (agentOfStep step start.claim).planned,
                   claimAgent := (agentOfStep step start.claim).claim } }
  let opened : Effect := { (default : Effect) with
    id := mid.s.lastEffect + 1 + 1, kind := EffectOpen,
    «open» := { kind := "start", subject := startSubject s.issue t.id t.«at» step.role,
                episode := mid.s.lastEffect + 1, owner := s.owner, workLimit := Core.StartBound, «until» := 0 } }
  refine ok_of_block_in (st := st) (m := m) (by_ := Core.EntrySuperseded) (tail := l ++ [held, opened])
    (fun hF => h.okIn hF) ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_
  · simpa only [emit_eq] using hmidi
  · simpa only [emit_eq] using hmido
  · simp only [emit_eq, hsm.applied, hq.applied, mootOwed_eq]; exact h.applied
  · simp only [emit_eq, hl, hqe, List.append_assoc, List.cons_append, List.nil_append, held, opened, o,
      hmidi, hmido, agentWaitSubject, startSubject]
  · intro x hx
    simp only [emit_eq, hsm.owed, hq.owed, mootOwed_eq, List.mem_filter] at hx
    exact Or.inl hx.1
  · refine paired_append s _ _ (paired_moots fun f hf => (hlk f hf).1)
      (paired_pair (show EffectAwaitAgent ≠ EffectOpen by decide) (o := opened.open) ?_ rfl rfl trivial)
    simp only [expects, held, opened, o, show ¬ (EffectAwaitAgent = EffectOweTask ∨ EffectAwaitAgent = EffectOweEntry)
      by decide, false_and, ↓reduceIte]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · rw [(hlk f hf).1]; decide
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact (show EffectAwaitAgent ≠ EffectClose by decide)
      · exact (show EffectOpen ≠ EffectClose by decide)
  · intro hE hT f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · refine taskMoot_ok (a := q) (E := st.effects ++ []) (by rw [hq.issue, mootOwed_eq]; exact h.issue)
        (by rw [hq.generation, mootOwed_eq]; exact h.generation) hqw
        (fun g hg => hE g (by simpa only [List.append_nil] using hg)) ?_ (hlk f hf).2
      exact ⟨rfl, Or.inl ⟨held, hT held (List.mem_append_right _ List.mem_cons_self), Or.inr rfl, rfl, hent⟩⟩
    · simp only [List.mem_cons, List.mem_nil_iff, or_false] at hf
      rcases hf with rfl | rfl
      · exact absurd hk (show EffectAwaitAgent ≠ EffectMoot by decide)
      · exact absurd hk (show EffectOpen ≠ EffectMoot by decide)
  · intro x _ hmx
    obtain ⟨h1, h2, h3⟩ := hm x hmx
    exact Or.inl ⟨rfl, Or.inl ⟨held, List.mem_append_right _ List.mem_cons_self,
      Or.inl ⟨Or.inr rfl, h1.symm, h2.symm, h3.symm, by rw [h1, h2]; exact hent, by rw [h1, h2, h3]; exact hrole⟩⟩⟩
  · simp only [emit_eq]
    rw [hsm.tasks, hq.tasks, mootOwed_eq]
    exact C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields ht rfl rfl)
  · simp only [emit_eq]
    rw [hsm.pull, hq.pull, mootOwed_eq]
    exact h.pull
  · intro x hx
    dsimp only at hx
    rcases mem_put hx with hx | hx
    · have hxq := hsm.waiters x hx
      rcases (show WaitersFrom st.s.agentWaiters [] q.s.agentWaiters by
          simpa only [mootOwed_eq] using hq.waiters) x hxq with ⟨w0, hw0, hs⟩ | ⟨g, hg, -⟩
      · exact Or.inl ⟨w0, hw0, hs⟩
      · exact absurd hg List.not_mem_nil
    · subst hx
      exact Or.inr ⟨held, List.mem_append_right _ List.mem_cons_self, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · simp only [emit_eq]
    rw [hsm.generation, hq.generation, mootOwed_eq]
    exact h.generation
  · simp only [emit_eq]
    rw [hsm.settings.1, hsm.settings.2, hq.settings.1, hq.settings.2, mootOwed_eq]
    exact h.settings

/-- An owe of a task's place and role withdraws what that task owes there, where the event enters it there
(`hent`). -/
theorem ok_moot_owe {st : Stepping} {m : Owed → Bool} {ow : Owe} (h : Pending s e A ow.task Core.EntrySuperseded st)
    (hm : ∀ o, m o = true → o.task = ow.task ∧ o.place = ow.place ∧ o.role = ow.role) (hr : ow.resent = false)
    (hent : MergeEntered s e ow.task ow.place) (hrole : C5Frames.RoleNamed s ow.task ow.place ow.role) :
    Ok s e A (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow) := by
  have hpair : Paired s (owedEffects (mootOwed st m Core.EntrySuperseded).s EffectOweTask
      ((mootOwed st m Core.EntrySuperseded).s.lastEffect + 1) ow) := by
    refine paired_pair (show EffectOweTask ≠ EffectOpen by decide) (o := ?_) ?_ rfl ?_ trivial
    · exact { kind := ObligationStep, subject := subjectOf s.issue ow.task ow.place ow.role ow.entry,
              episode := (mootOwed st m Core.EntrySuperseded).s.lastEffect + 1, owner := s.owner,
              workLimit := Core.DeliverBound, «until» := 0 }
    · simp only [expects, true_or, hr, and_self, ↓reduceIte]
    · simp only [owedEffects, mootOwed_eq, h.issue, h.owner]
  refine ok_of_pending (m := m) (by_ := Core.EntrySuperseded) (tail := owedEffects (mootOwed st m Core.EntrySuperseded).s
      EffectOweTask ((mootOwed st m Core.EntrySuperseded).s.lastEffect + 1) ow) h
    ⟨rfl, Or.inl ⟨_, List.mem_cons_self, Or.inl rfl, rfl, hent⟩⟩ ?_ ?_ ?_ ?_ ?_ hpair ?_ ?_ ?_
    (by simpa only [owe_eq, mootOwed_eq] using h.pull) (WaitersFrom.of_eq (by simp only [owe_eq, mootOwed_eq]))
    (by simpa only [owe_eq, mootOwed_eq] using h.generation) (by simpa only [owe_eq, mootOwed_eq] using h.settings)
  · simp only [owe_eq, mootOwed_eq, h.issue]
  · simp only [owe_eq, mootOwed_eq, h.owner]
  · simp only [owe_eq, mootOwed_eq, h.applied]
  · simp only [owe_eq, mootOwed_eq, List.append_assoc]
  · intro o ho
    simp only [owe_eq, mootOwed_eq, List.mem_append, List.mem_filter, List.mem_singleton] at ho
    rcases ho with ⟨ho, -⟩ | rfl
    · exact Or.inl ho
    · simp only [mootOwed_eq]
      exact Or.inr ⟨_, List.mem_cons_self, Or.inl rfl, hr, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · intro f hf
    simp only [owedEffects, List.mem_cons, List.mem_nil_iff, or_false] at hf
    rcases hf with rfl | rfl
    · exact ⟨show EffectOweTask ≠ EffectClose by decide, show EffectOweTask ≠ EffectMoot by decide⟩
    · exact ⟨show EffectOpen ≠ EffectClose by decide, show EffectOpen ≠ EffectMoot by decide⟩
  · intro o _ hmo
    obtain ⟨h1, h2, h3⟩ := hm o hmo
    exact Or.inl ⟨rfl, Or.inl ⟨_, List.mem_cons_self,
      Or.inl ⟨Or.inl rfl, h1.symm, h2.symm, h3.symm, by rw [h1, h2]; exact hent, by rw [h1, h2, h3]; exact hrole⟩⟩⟩
  · simpa only [owe_eq, mootOwed_eq] using h.lines

theorem ok_moot_owe_frame {st mid : Stepping} {m : Owed → Bool} {ow : Owe}
    (h : Pending s e A ow.task Core.EntrySuperseded st)
    (hm : ∀ o, m o = true → o.task = ow.task ∧ o.place = ow.place ∧ o.role = ow.role)
    (hr : ow.resent = false) (hent : MergeEntered s e ow.task ow.place)
    (hrole : C5Frames.RoleNamed s ow.task ow.place ow.role)
    (hi : mid.s.issue = (mootOwed st m Core.EntrySuperseded).s.issue)
    (ho : mid.s.owner = (mootOwed st m Core.EntrySuperseded).s.owner)
    (ha : mid.s.applied = (mootOwed st m Core.EntrySuperseded).s.applied)
    (hd : mid.s.owed = (mootOwed st m Core.EntrySuperseded).s.owed)
    (hl : mid.s.lastEffect = (mootOwed st m Core.EntrySuperseded).s.lastEffect)
    (he : mid.effects = (mootOwed st m Core.EntrySuperseded).effects)
    (hln : mid.s.tasks = st.s.tasks) (hpull : mid.s.pullRequest = st.s.pullRequest)
    (hwt : mid.s.agentWaiters = st.s.agentWaiters) (hg : mid.s.generation = st.s.generation)
    (hset : mid.s.attests = st.s.attests ∧ mid.s.lingers = st.s.lingers) :
    Ok s e A (owe mid EffectOweTask ow) := by
  have base := ok_moot_owe h hm hr hent hrole
  have heff : (owe mid EffectOweTask ow).effects =
      (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow).effects := by
    simp only [owe_eq, owedEffects, he, hi, ho, hl]
  have owed : (owe mid EffectOweTask ow).s.owed =
      (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow).s.owed := by
    simp only [owe_eq, hd, hl]
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · simpa only [owe_eq, hi, mootOwed_eq] using h.issue
  · simpa only [owe_eq, ho, mootOwed_eq] using h.owner
  · simpa only [owe_eq, ha, mootOwed_eq] using h.applied
  · rw [heff]; exact base.good
  · intro o hmem
    rw [owed] at hmem
    rw [heff]
    exact base.owed o hmem
  · simpa only [owe_eq, hln] using h.lines
  · simpa only [owe_eq, hpull] using h.pull
  · intro w hw
    have hw' : w ∈ (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow).s.agentWaiters := by
      simpa only [owe_eq, hwt, mootOwed_eq] using hw
    rw [heff]
    exact base.waiters w hw'
  · simpa only [owe_eq, hg] using h.generation
  · simp only [owe_eq, hset.1, hset.2]
    exact h.settings

theorem ok_moot_mergeBase {st : Stepping} {t : Task} {m : Owed → Bool}
    (h : Pending s e A t.id Core.EntrySuperseded st) (ht : C5Frames.Linked s t)
    (hphase : (stepAt t t.«at»).1.phase = Merging)
    (hstate : t.pullState = PullRequestMerged)
    (hbase : t.pullMergedIntoIssueBase = true)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)
    (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (mootOwed st m Core.EntrySuperseded) := by
  obtain ⟨original, horig, hid', hphase', -, hps, hpm⟩ := C5Frames.linked_merging_pull ht hphase
  refine ok_of_pending (m := m) (by_ := Core.EntrySuperseded) (tail := []) h
    ⟨rfl, Or.inr (Or.inr ⟨original, horig, hid', hps.trans hstate, hpm.trans hbase, t.«at», hphase',
      hid' ▸ hent⟩)⟩ ?_ ?_ ?_ ?_ ?_ trivial ?_ ?_ ?_ ?_
    (WaitersFrom.of_eq (by simp only [mootOwed_eq])) (by simpa only [mootOwed_eq] using h.generation)
    (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · simp
  · intro o _ hmo
    obtain ⟨hid, hp, hr⟩ := hm o hmo
    obtain ⟨original, horig, hid', hphase', hrole', hps, hpm⟩ := C5Frames.linked_merging_pull ht hphase
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inl ⟨?_, by rw [hid, hp]; exact hent⟩))⟩
    refine ⟨original, horig, hid'.trans hid.symm, hps.trans hstate, hpm.trans hbase, ?_, ?_⟩
    · rw [hp]; exact hphase'
    · rw [hp]; exact hrole'.trans hr.symm
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull

/-- The place after a place is another place: Int64's `+ 1` wraps, and never to the same value. -/
theorem int64_add_one_ne (x : Int64) : x + 1 ≠ x := by
  intro h
  have h2 := congrArg (fun y : Int64 => y.toBitVec.toNat) h
  have hlt := x.toBitVec.isLt
  simp only [Int64.toBitVec_add, BitVec.toNat_add] at h2
  simp at h2
  omega

/-- The withdrawal of the place a task leaves (LEGION's decision of 2026-12-19 04:37:14Z): each start it moots, no
longer wanted, is owed to the task `id` at `p`, which the event moves that task off (`hleft`: it enters it at another
place). -/
theorem ok_moot_left {st : Stepping} {id : String} {p : Int64} (h : Ok s e A st)
    (hleft : C5Frames.DistinctTasks s → ∃ q, q ≠ p ∧ C5Frames.EnteredByEvent s e id q) :
    Ok s e A (mootOwed st (fun o => o.task == id && o.place == p) Core.NoLongerWanted) := by
  refine ok_of_block (m := fun o => o.task == id && o.place == p) (by_ := Core.NoLongerWanted) (tail := []) h
    ?_ ?_ ?_ ?_ ?_ trivial (by simp) ?_ ?_ ?_ (WaitersFrom.of_eq (by simp only [mootOwed_eq]))
    (by simpa only [mootOwed_eq] using h.generation) (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · intro o _ hmo
    simp only [Bool.and_eq_true, beq_iff_eq] at hmo
    refine Or.inr (Or.inr ⟨rfl, fun hd => ?_⟩)
    obtain ⟨q, hq, hE⟩ := hleft hd
    exact ⟨q, by rw [hmo.2]; exact hq, by rw [hmo.1]; exact hE⟩
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull

/-- A reset's withdrawal of the starts owed at a place of the input task `t`'s reruns, of the role of its step there
(`supersedeReruns`, `RerunOweSuperseded`). -/
theorem ok_moot_rerunSupersede {st : Stepping} {t : Task} {place : Int64} {role : String} (h : Ok s e A st)
    (hev : e.kind = EventPullRequest) (ht : t ∈ s.tasks) (hp : place ∈ t.reruns) (hstep : (stepAt t place).2 = true)
    (hrole : (stepAt t place).1.role = role) :
    Ok s e A (mootOwed st (fun o => o.task == t.id && o.place == place && o.role == role) Core.EntrySuperseded) := by
  refine ok_of_block (m := fun o => o.task == t.id && o.place == place && o.role == role)
    (by_ := Core.EntrySuperseded) (tail := []) h
    ?_ ?_ ?_ ?_ ?_ trivial (by simp) ?_ ?_ ?_ (WaitersFrom.of_eq (by simp only [mootOwed_eq]))
    (by simpa only [mootOwed_eq] using h.generation) (by simpa only [mootOwed_eq] using h.settings)
  · simpa only [mootOwed_eq] using h.issue
  · simpa only [mootOwed_eq] using h.owner
  · simpa only [mootOwed_eq] using h.applied
  · simp only [mootOwed_eq, List.append_nil]
  · intro o ho
    simp only [mootOwed_eq, List.mem_filter] at ho
    exact Or.inl ho.1
  · intro o _ hmo
    simp only [Bool.and_eq_true, beq_iff_eq] at hmo
    obtain ⟨⟨h1, h2⟩, h3⟩ := hmo
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr (Or.inr ⟨hev, t, ht, h1.symm, ?_, ?_, ?_⟩)))⟩
    · rw [h2]; exact hp
    · rw [h2]; exact hstep
    · rw [h2, h3]; exact hrole
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull

/-- A return's leaving of its place (`leftFrom`): to another place, the withdrawal `ok_moot_left` keeps, where the
event enters the task at another place (`hleft`); to its own place, nothing. -/
theorem Ok.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Ok s e A st)
    (hleft : d ≠ t.«at» → C5Frames.DistinctTasks s → ∃ q, q ≠ t.«at» ∧ C5Frames.EnteredByEvent s e t.id q) :
    Ok s e A (leftFrom st t d) := by
  unfold Workflow.leftFrom
  split
  · rename_i hd
    exact ok_moot_left h (hleft (by simpa using hd))
  · exact h

/-- A take-merge at a merging step `line` of `t`'s place withdraws what `t` owes there for that step's role, where the
event enters `t` there (`hent`). -/
theorem ok_moot_takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String}
    {ended : Notice} {m : Owed → Bool} (h : Pending s e A t.id Core.EntrySuperseded st) (ht : C5Frames.Linked s t)
    (hline : (stepAt t t.«at»).1 = line) (hphase : line.phase = Merging)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = line.role)
    (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (takeMerge (mootOwed st m Core.EntrySuperseded) t line claim ended) := by
  let pre := mootOwed st m Core.EntrySuperseded
  let merge : Effect :=
    { (default : Effect) with
      kind := EffectTakeMerge
      step := { (default : StepRecord) with task := t.id, place := t.«at», role := line.role, claim }
      merge := { repo := t.pullRepo, number := t.pullNumber } }
  let notice : Effect := { (default : Effect) with kind := EffectNotice, notice := ended }
  let tail := if ended.kind != "" then
      [{ notice with id := pre.s.lastEffect + 1 }, { merge with id := pre.s.lastEffect + 1 + 1 }]
    else [{ merge with id := pre.s.lastEffect + 1 }]
  have hmerge : TaskWithdrawnBy s e tail t.id Core.EntrySuperseded := by
    refine ⟨rfl, Or.inr (Or.inl ?_)⟩
    by_cases hn : ended.kind = ""
    · exact ⟨{ merge with id := pre.s.lastEffect + 1 }, by simp [tail, hn], rfl, rfl, hent⟩
    · exact ⟨{ merge with id := pre.s.lastEffect + 1 + 1 }, by simp [tail, hn], rfl, rfl, hent⟩
  refine ok_of_pending (m := m) (by_ := Core.EntrySuperseded) (tail := tail) h hmerge ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_
    (WaitersFrom.of_eq (by by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn]))
    (by by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.generation])
    (by by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.settings])
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.issue]
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.owner]
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.applied]
  · by_cases hn : ended.kind = "" <;>
      simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, pre, tail, notice, merge, hn, List.append_assoc]
  · intro o ho
    by_cases hn : ended.kind = "" <;>
      simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn] at ho <;> exact Or.inl ho.1
  · by_cases hn : ended.kind = "" <;>
      simp [tail, notice, merge, hn, Paired, expects, EffectNotice, EffectTakeMerge, EffectOpen, EffectOweTask,
        EffectOweEntry, EffectAwaitAgent]
  · intro f hf
    by_cases hn : ended.kind = "" <;>
      simp [tail, hn, notice, merge] at hf <;> rcases hf with rfl | rfl <;>
      simp [EffectNotice, EffectTakeMerge, EffectClose, EffectMoot]
  · intro o _ hmo
    obtain ⟨hid, hp, hr⟩ := hm o hmo
    obtain ⟨original, horig, hid', hphase', hrole'⟩ := C5Frames.linked_merging ht (by rw [hline]; exact hphase)
    refine Or.inl ⟨rfl, Or.inr (Or.inl ⟨⟨?_, original, horig, hid'.trans hid.symm, by rw [hp]; exact hphase',
      by rw [hp, hr, hrole', hline]⟩, by rw [hid, hp]; exact hent⟩)⟩
    by_cases hn : ended.kind = ""
    · refine ⟨{ merge with id := pre.s.lastEffect + 1 }, ?_, ?_, ?_, ?_, ?_⟩ <;>
        simp [tail, hn, merge, ← hid, ← hp, ← hr]
    · refine ⟨{ merge with id := pre.s.lastEffect + 1 + 1 }, ?_, ?_, ?_, ?_, ?_⟩ <;>
        simp [tail, hn, merge, ← hid, ← hp, ← hr]
  · by_cases hn : ended.kind = "" <;>
      simpa [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn] using
        (C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields ht rfl rfl) :
          C5Frames.LinesFrom s (putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying }))
  · by_cases hn : ended.kind = "" <;> simpa [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn] using h.pull

theorem id_pure {α : Type} (x : α) : (pure x : Id α) = x := rfl

theorem id_run {α : Type} (x : Id α) : Id.run x = x := rfl

/-- The wait for a verifying writes one task's wait: no obligation opens, closes or is withdrawn. -/
theorem Ok.waitVerifying {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (waitVerifying st ti) := by
  unfold Workflow.waitVerifying
  split
  · exact h
  · exact ok_update h (C5Frames.lines_putTask h.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl))

/-- The settle pass's rejoin of a task that implements nothing, at an event that runs that pass with attestation on
(`hev`, `ha`, `hl`): its join answers for the task's withdrawn owed work, and since INFRA-6532 spec R7 (revised
2026-12-19) the moot of the round obligation the task held is a `RoundMootOK` (an input task, its round not 0). -/
theorem Ok.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff) (ha : s.attests = true)
    (hl : s.lingers = false) : Ok s e A (rejoinAttester st ti c) := by
  unfold Workflow.rejoinAttester
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run, clearRejoinedRound_eq]
  split
  · exact h
  · rename_i hg
    split
    · exact Ok.waitVerifying h
    have hg' : implements (st.s.tasks.getD ti default) = false ∧
        (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 = true := by
      revert hg
      cases implements (st.s.tasks.getD ti default) <;>
        cases (stepAt (st.s.tasks.getD ti default) (firstAttesting (st.s.tasks.getD ti default))).2 <;> simp
    have hj : C5Frames.JoinedByEvent s e (st.s.tasks.getD ti default).id := by
      refine ⟨hev, ha, hl, ?_⟩
      rcases C5Frames.linked_getD h.lines ti with ⟨hnil, -⟩ | ⟨original, ho, hid, hline, -, -, -⟩
      · exfalso
        have h2 := hg'.2
        generalize st.s.tasks.getD ti default = T at hnil h2
        unfold stepAt firstAttesting at h2
        simp [hnil] at h2
      · refine ⟨original, ho, hid, ?_, ?_⟩
        · unfold implements; rw [hline]; exact hg'.1
        · unfold stepAt firstAttesting; rw [hline]; exact hg'.2
    have hround : (st.s.tasks.getD ti default).round ≠ 0 →
        ∃ u ∈ s.tasks, u.id = (st.s.tasks.getD ti default).id := fun h0 => by
      rcases C5Frames.linked_getD h.lines ti with ⟨-, -, hz⟩ | ⟨original, ho, hid, -, -⟩
      · exact absurd hz h0
      · exact ⟨original, ho, hid⟩
    have hrev : RoundEvent e := hev.elim (fun h1 => Or.inl h1.1) (fun h1 => Or.inr (Or.inr h1))
    split
    · rename_i hr0
      have hr0' : (st.s.tasks.getD ti default).round ≠ 0 := by simpa using hr0
      refine ok_of_block_in (m := fun o => o.task == (st.s.tasks.getD ti default).id) (by_ := Core.EntrySuperseded)
        (tail := [?rm, ?jr]) (fun hF => h.okIn hF) ?hir ?hor ?har ?heffr ?howedr ?hpr ?hcr ?hmtr ?hwr ?hlinesr
          (by simpa only [emit_eq, mootOwed_eq] using h.pull) (WaitersFrom.of_eq (by simp only [emit_eq, mootOwed_eq]))
          (by ok_gen) (by ok_set)
      case heffr =>
        simp only [emit_eq, mootOwed_eq, List.append_assoc]
        rfl
      case hir => simp only [emit_eq, mootOwed_eq, h.issue]
      case hor => simp only [emit_eq, mootOwed_eq, h.owner]
      case har => simp only [emit_eq, mootOwed_eq, h.applied]
      case howedr =>
        intro o hoo
        simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
        exact Or.inl hoo.1
      case hpr =>
        exact paired_cons_plain (show EffectMoot ≠ EffectOpen by decide)
          (expects_none (show ¬ (EffectMoot = EffectOweTask ∨ EffectMoot = EffectOweEntry) by decide)
            (show EffectMoot ≠ EffectAwaitAgent by decide))
          (paired_cons_plain (show EffectJoin ≠ EffectOpen by decide)
            (expects_none (show ¬ (EffectJoin = EffectOweTask ∨ EffectJoin = EffectOweEntry) by decide)
              (show EffectJoin ≠ EffectAwaitAgent by decide)) trivial)
      case hcr =>
        intro f hf
        simp only [List.mem_cons, List.mem_singleton, List.not_mem_nil, or_false] at hf
        rcases hf with rfl | rfl
        · exact show EffectMoot ≠ EffectClose by decide
        · exact show EffectJoin ≠ EffectClose by decide
      case hmtr =>
        intro _ _ f hf hk
        simp only [List.mem_cons, List.mem_singleton, List.not_mem_nil, or_false] at hf
        rcases hf with rfl | rfl
        · obtain ⟨u, hu, hid⟩ := hround hr0'
          refine Or.inr (Or.inr ⟨rfl, hrev, rfl, hr0', u, hu, ?_⟩)
          show roundSubject st.s.issue (st.s.tasks.getD ti default).id = roundSubject s.issue u.id
          rw [hid, h.issue]
        · exact absurd hk (show EffectJoin ≠ EffectMoot by decide)
      case hwr =>
        intro o _ hmo
        exact Or.inl ⟨rfl, Or.inl ⟨_, List.mem_cons_of_mem _ (List.mem_singleton_self _),
          Or.inr ⟨rfl, (beq_iff_eq.mp hmo).symm, by rw [beq_iff_eq.mp hmo]; exact hj⟩⟩⟩
      case hlinesr =>
        simp only [emit_eq, mootOwed_eq]
        exact C5Frames.lines_putTask h.lines (C5Frames.linked_reruns (C5Frames.linked_getD h.lines ti) rfl rfl
          (fun p hp => by simp at hp))
    · refine ok_of_block (m := fun o => o.task == (st.s.tasks.getD ti default).id) (by_ := Core.EntrySuperseded)
        (tail := [?j]) h ?hi ?ho ?ha ?heff ?howed ?hp ?hk ?hw ?hlines
          (by simpa only [emit_eq, mootOwed_eq] using h.pull) (WaitersFrom.of_eq (by simp only [emit_eq, mootOwed_eq]))
      case heff =>
        simp only [emit_eq, mootOwed_eq, List.append_assoc]
        rfl
      case hi => simp only [emit_eq, mootOwed_eq, h.issue]
      case ho => simp only [emit_eq, mootOwed_eq, h.owner]
      case ha => simp only [emit_eq, mootOwed_eq, h.applied]
      case howed =>
        intro o hoo
        simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
        exact Or.inl hoo.1
      case hp =>
        exact paired_cons_plain (show EffectJoin ≠ EffectOpen by decide)
          (expects_none (show ¬ (EffectJoin = EffectOweTask ∨ EffectJoin = EffectOweEntry) by decide)
            (show EffectJoin ≠ EffectAwaitAgent by decide)) trivial
      case hk =>
        intro f hf
        simp only [List.mem_singleton] at hf
        subst hf
        exact ⟨show EffectJoin ≠ EffectClose by decide, show EffectJoin ≠ EffectMoot by decide⟩
      case hw =>
        intro o _ hmo
        exact Or.inl ⟨rfl, Or.inl ⟨_, List.mem_singleton_self _,
          Or.inr ⟨rfl, (beq_iff_eq.mp hmo).symm, by rw [beq_iff_eq.mp hmo]; exact hj⟩⟩⟩
      case hlines =>
        simp only [emit_eq, mootOwed_eq]
        exact C5Frames.lines_putTask h.lines (C5Frames.linked_reruns (C5Frames.linked_getD h.lines ti) rfl rfl
          (fun p hp => by simp at hp))

/-! ## The failed input an `owe_task` carries -/

/-- An effect without the failed input its `owe_task` may carry, nor the place of the step an owner's sign-off accepted
(`Owe.accepted`): what C5 reads of it. -/
def strip (f : Effect) : Effect := { f with owe.failed := default, owe.accepted := 0 }

theorem strip_unaccepted (f : Effect) : strip (unaccepted f) = strip f := rfl

/-- Two lists that read the same but for the accepted place read the same up to `strip`. -/
theorem strip_of_unaccepted {l l' : List Effect} (h : l.map unaccepted = l'.map unaccepted) :
    l.map strip = l'.map strip := by
  have h' := congrArg (List.map strip) h
  rw [List.map_map, List.map_map] at h'
  have e : ∀ m : List Effect, m.map (strip ∘ unaccepted) = m.map strip := fun m =>
    List.map_congr_left fun f _ => strip_unaccepted f
  rw [e, e] at h'
  exact h'

theorem paired_strip (s : State) : ∀ l : List Effect, Paired s (l.map strip) ↔ Paired s l
  | [] => Iff.rfl
  | [_] => Iff.rfl
  | f :: g :: rest => by
    have e1 : expects s (strip f) = expects s f := rfl
    simp only [List.map_cons, Paired, e1]
    cases expects s f with
    | none => exact and_congr Iff.rfl (by simpa only [List.map_cons] using paired_strip s (g :: rest))
    | some o => exact and_congr Iff.rfl (and_congr Iff.rfl (and_congr Iff.rfl (paired_strip s rest)))

theorem mem_strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {g : Effect} (hg : g ∈ l) :
    ∃ g' ∈ l', strip g' = strip g := by
  have : strip g ∈ l'.map strip := hm ▸ List.mem_map_of_mem hg
  exact List.mem_map.mp this

theorem OwedBy.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {o : Owed} (h : OwedBy l o) :
    OwedBy l' o := by
  obtain ⟨g, hg, hk, hr, h1, h2, h3, h4, h5, h6⟩ := h
  obtain ⟨g', hg', he⟩ := mem_strip hm hg
  have hk' : g'.kind = g.kind := congrArg (fun x => x.kind) he
  refine ⟨g', hg', hk' ▸ hk, (congrArg (fun x => x.owe.resent) he).trans hr,
    (congrArg (fun x => x.id) he).trans h1, (congrArg (fun x => x.owe.claim) he).trans h2,
    (congrArg (fun x => x.owe.task) he).trans h3, (congrArg (fun x => x.owe.place) he).trans h4,
    (congrArg (fun x => x.owe.role) he).trans h5, (congrArg (fun x => x.owe.entry) he).trans h6⟩

theorem HeldIn.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {w : AgentWaiter} (h : HeldIn l w) :
    HeldIn l' w := by
  obtain ⟨g, hg, h1, h2, h3, h4, h5, h6⟩ := h
  obtain ⟨g', hg', he⟩ := mem_strip hm hg
  exact ⟨g', hg', (congrArg (fun x => x.kind) he).trans h1, (congrArg (fun x => x.id) he).trans h2,
    (congrArg (fun x => x.owe.task) he).trans h3, (congrArg (fun x => x.owe.place) he).trans h4,
    (congrArg (fun x => x.owe.role) he).trans h5, (congrArg (fun x => x.agentWait.generation) he).trans h6⟩

theorem NamesStart.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {ep : Core.EffectID} {sub : String}
    {w : AgentWaiter} (h : NamesStart s l ep sub w) : NamesStart s l' ep sub w :=
  ⟨h.1, h.2.1.imp id (HeldIn.strip hm), h.2.2⟩

theorem EnteredAgain.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {task : String}
    (h : EnteredAgain s e l task) : EnteredAgain s e l' task := by
  rcases h with ⟨g, hg, hk, ht, hent⟩ | ⟨g, hg, hk, ht, hen⟩ | h
  · obtain ⟨g', hg', he⟩ := mem_strip hm hg
    have hk' : g'.kind = g.kind := congrArg (fun x => x.kind) he
    exact Or.inl ⟨g', hg', hk' ▸ hk, (congrArg (fun x => x.owe.task) he).trans ht,
      (congrArg (fun x => x.owe.place) he) ▸ hent⟩
  · obtain ⟨g', hg', he⟩ := mem_strip hm hg
    exact Or.inr (Or.inl ⟨g', hg', (congrArg (fun x => x.kind) he).trans hk,
      (congrArg (fun x => x.step.task) he).trans ht, (congrArg (fun x => x.step.place) he) ▸ hen⟩)
  · exact Or.inr (Or.inr h)

theorem TaskWithdrawnBy.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {task : String}
    {by_ : Core.Withdrawal} (h : TaskWithdrawnBy s e l task by_) : TaskWithdrawnBy s e l' task by_ := by
  obtain ⟨hb, h⟩ := h
  exact ⟨hb, h.strip hm⟩

theorem StartWithdrawn.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {w : AgentWaiter}
    {by_ : Core.Withdrawal} (h : StartWithdrawn s e l w by_) : StartWithdrawn s e l' w by_ := by
  rcases h with h | ⟨word, hw, hg⟩ | h
  · exact Or.inl h
  · exact Or.inr (Or.inl ⟨word, hw.strip hm, hg⟩)
  · exact Or.inr (Or.inr h)

theorem CloseOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : CloseOK s e l f) :
    CloseOK s e l' f := by
  rcases h with h | ⟨hk, ho, w, hn, ha⟩
  · exact Or.inl h
  · exact Or.inr ⟨hk, ho, w, hn.strip hm, ha⟩

theorem MootOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : MootOK s e l f) :
    MootOK s e l' f := by
  rcases h with ⟨o, ho, hf, hw⟩ | ⟨hk, w, hn, hw⟩ | hr
  · left
    refine ⟨o, ho.imp id (OwedBy.strip hm), hf, ?_⟩
    rcases hw with ⟨hb, hw⟩ | ⟨hb, hev, hent, g, hg, h1, h2, h3, h4, h5⟩ | hl
    · refine Or.inl ⟨hb, ?_⟩
      rcases hw with ⟨g, hg, hr⟩ | hmt | h
      · obtain ⟨g', hg', he⟩ := mem_strip hm hg
        refine Or.inl ⟨g', hg', ?_⟩
        rcases hr with ⟨h1, h2, h3, h4, h5⟩ | ⟨h1, h2, h6⟩
        · have hk : g'.kind = g.kind := congrArg (fun x => x.kind) he
          exact Or.inl ⟨hk ▸ h1, (congrArg (fun x => x.owe.task) he).trans h2,
            (congrArg (fun x => x.owe.place) he).trans h3, (congrArg (fun x => x.owe.role) he).trans h4, h5⟩
        · exact Or.inr ⟨(congrArg (fun x => x.kind) he).trans h1, (congrArg (fun x => x.join.task) he).trans h2, h6⟩
      · obtain ⟨⟨⟨g, hg, h1, h2, h3, h4⟩, hmg⟩, hen⟩ := hmt
        obtain ⟨g', hg', he⟩ := mem_strip hm hg
        exact Or.inr (Or.inl ⟨⟨⟨g', hg', (congrArg (fun x => x.kind) he).trans h1,
          (congrArg (fun x => x.step.task) he).trans h2, (congrArg (fun x => x.step.place) he).trans h3,
          (congrArg (fun x => x.step.role) he).trans h4⟩, hmg⟩, hen⟩)
      · exact Or.inr (Or.inr h)
    · obtain ⟨g', hg', he⟩ := mem_strip hm hg
      exact Or.inr (Or.inl ⟨hb, hev, hent, g', hg', (congrArg (fun x => x.kind) he).trans h1,
        (congrArg (fun x => x.step.result) he).trans h2, (congrArg (fun x => x.step.task) he).trans h3,
        (congrArg (fun x => x.step.role) he).trans h4, (congrArg (fun x => x.step.entry) he).trans h5⟩)
    · exact Or.inr (Or.inr hl)
  · exact Or.inr (Or.inl ⟨hk, w, hn.strip hm, hw.strip hm⟩)
  · exact Or.inr (Or.inr hr)

theorem map_set_getD_idem {α : Type} [Inhabited α] (f : α → α) (hf : ∀ x, f (f x) = f x) :
    ∀ (l : List α) (i : Nat), (l.map f).set i (f (l.getD i default)) = l.map f
  | [], _ => rfl
  | a :: l, 0 => by simp
  | a :: l, i + 1 => by
    simp only [List.map_cons, List.set_cons_succ, List.getD_cons_succ]
    rw [map_set_getD_idem f hf l i]

theorem oweFailedFrom_strip (effs : List Effect) («from» : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effs «from» id why).map strip = effs.map strip := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · rfl
  · simp only [id_pure, id_run]
    rw [List.map_set]
    exact map_set_getD_idem strip (fun _ => rfl) effs _

/-- A stepping whose effects are `x`'s up to `strip` is `Ok` where `x` is. -/
theorem ok_of_strip {x : Stepping} {l : List Effect} (h : Ok s e A x) (hm : x.effects.map strip = l.map strip) :
    Ok s e A { x with effects := l } := by
  refine ⟨h.issue, h.owner, h.applied, ⟨?_, ?_, ?_⟩, ?_, h.lines, h.pull, fun w hw => ?_, h.generation, h.settings⟩
  · exact (paired_strip s _).mp (hm ▸ (paired_strip s _).mpr h.good.1)
  · intro f hf hk
    obtain ⟨g, hg, he⟩ := mem_strip hm.symm hf
    have : CloseOK s e x.effects (Workflow.strip g) :=
      h.good.2.1 g hg ((congrArg (fun x => x.kind) he).trans hk)
    rw [he] at this
    exact CloseOK.strip hm this
  · intro f hf hk
    obtain ⟨g, hg, he⟩ := mem_strip hm.symm hf
    have : MootOK s e x.effects (Workflow.strip g) :=
      h.good.2.2 g hg ((congrArg (fun x => x.kind) he).trans hk)
    rw [he] at this
    exact MootOK.strip hm this
  · intro o ho
    exact (h.owed o ho).imp (fun x => x) (OwedBy.strip hm)
  · exact (h.waiters w hw).imp (fun x => x) fun ho => ho.imp (fun x => x) (HeldIn.strip hm)

theorem ok_oweFailedFrom {x : Stepping} {«from» : Nat} {id : String} {why : FailedInput} (h : Ok s e A x) :
    Ok s e A { x with effects := oweFailedFrom x.effects «from» id why } :=
  ok_of_strip h (oweFailedFrom_strip x.effects «from» id why).symm

/-- The sign-off's mark of the accepted place keeps every effect up to `strip`, so it keeps `Ok`. -/
theorem ok_markAccepted {x : Stepping} {n : Nat} {id : String} {a : Int64} (h : Ok s e A x) :
    Ok s e A { x with effects := markAccepted x.effects n id a } :=
  ok_of_strip h (markAccepted_map strip (fun _ => rfl) x.effects n id a).symm

/-- The sign-off's move (`acceptedMove`) keeps `Ok`. -/
theorem Ok.acceptedMove {x : Stepping} {p : Phase} {t : Task} {n : Nat} (h : Ok s e A x) :
    Ok s e A (acceptedMove p t n x) := by
  rcases acceptedMove_cases p t n x with he | ⟨-, he⟩ <;> rw [he]
  · exact h
  · exact ok_markAccepted h

theorem Ok.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ok_step2

theorem holdsStart_agentWaiters (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) (reason : String) :
    (holdsStart st t mb c n reason).2.s.agentWaiters = st.s.agentWaiters := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run]
  repeat' (first | split | rfl | simp only [emit, tellEnded])

theorem rememberHeldRetroAgent_agentWaiters (st : Stepping) (task : String) :
    (rememberHeldRetroAgent st task).s.agentWaiters = st.s.agentWaiters := by
  unfold rememberHeldRetroAgent rememberRunningAgent
  simp only [Id.run]
  repeat' (first | split | rfl)

/-- An entry from an agent wait holds no start and withdraws none. -/
theorem enterReady_agentWaiters (st : Stepping) (t : Task) (step : LineStep) (claim reason : String) (mb : Bool)
    (c : Handoff) (n : Notice) (failed : FailedInput) (fresh : Bool) :
    (enterReady st t step claim mb c reason n true failed fresh).s.agentWaiters = st.s.agentWaiters := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2,
    Workflow.enterReady, Workflow.takeMerge, Workflow.rememberRunningAgent, Bool.not_true, Bool.false_eq_true,
    ↓reduceIte, Id.run]
  repeat' (first | split | rfl | simp only [emit, tellEnded, owe_eq, mootOwed_eq])

set_option maxHeartbeats 2000000 in
theorem Ok.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {movedBack fromAgent : Bool}
    {carried : Handoff} {ended : Notice} {failed : FailedInput} {fresh : Bool}
    (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hstep : step = (stepAt t t.«at»).1) (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (enterReady st t step claim movedBack carried reason ended fromAgent failed fresh) := by
  subst hstep
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : Pending s e A t.id Core.EntrySuperseded pre := by
    subst hpre
    repeat' ok_step
  clear hpre
  repeat' ok_entry_step

/-- `t` stands at `j` of `st`'s tasks, whose ids are distinct: the task `enter` finds again after a
`holdsStart` that holds nothing is `t`'s id at `t`'s place. -/
theorem holdsStart_reload {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String} {j : Nat}
    (hti : taskIndex st.s.tasks t.id = (j, true)) (hjt : st.s.tasks.getD j default = t)
    (hf : (holdsStart st t mb c n reason).1 = false) :
    ((holdsStart st t mb c n reason).2.s.tasks.getD (taskIndex (holdsStart st t mb c n reason).2.s.tasks t.id).1
        default).id = t.id ∧
      ((holdsStart st t mb c n reason).2.s.tasks.getD (taskIndex (holdsStart st t mb c n reason).2.s.tasks t.id).1
        default).«at» = t.«at» := by
  have hj : j < st.s.tasks.length := by
    have := (C5Frames.taskIndex_found (l := st.s.tasks) (id := t.id) (by rw [hti])).1
    rwa [hti] at this
  unfold holdsStart at hf ⊢
  simp only [Id.run, hti] at hf ⊢
  split
  · next h1 => simp [h1] at hf
  next h1 =>
  split
  · next h2 => simp [h1, h2] at hf
  next h2 =>
  split
  · have hids : (st.s.tasks.set j { t with retroHeldTold := [] }).map (·.id) = st.s.tasks.map (·.id) :=
      C5Frames.map_id_set (by rw [hjt])
    show ((st.s.tasks.set j _).getD (taskIndex (st.s.tasks.set j _) t.id).1 default).id = t.id ∧
      ((st.s.tasks.set j _).getD (taskIndex (st.s.tasks.set j _) t.id).1 default).«at» = t.«at»
    rw [C5Frames.taskIndex_ids hids, hti, C5Frames.getD_set_self hj]
    exact ⟨rfl, rfl⟩
  · show (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).id = t.id ∧
      (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default).«at» = t.«at»
    rw [hti, hjt]
    exact ⟨rfl, rfl⟩

/-- `t` stands in `st` at the first index of its id: the task `enter` finds again. -/
def StandsIn (s : State) (st : Stepping) (t : Task) : Prop :=
  C5Frames.DistinctTasks s → ∃ j, taskIndex st.s.tasks t.id = (j, true) ∧ st.s.tasks.getD j default = t

/-- A task written at the first index of its id stands there. -/
theorem stands_put {l : List Task} {i : Nat} {x : Task} (hti : taskIndex l x.id = (i, true))
    (hid : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = (i, true) ∧ (l.set i x).getD i default = x := by
  have hl : i < l.length := by
    have := (C5Frames.taskIndex_found (l := l) (id := x.id) (by rw [hti])).1
    rwa [hti] at this
  exact ⟨by rw [C5Frames.taskIndex_ids (C5Frames.map_id_set hid)]; exact hti, C5Frames.getD_set_self hl⟩

/-! ## S3: the steps that run again in place at the merge, and what the merger is told -/

/-- Events whose entries or settles can start a stale step at its own place. -/
def RerunEvent (s : State) (e : Event) : Prop :=
  e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventPullRequest ∨ e.kind = EventSettle ∨
    e.kind = EventSignOff ∨ e.kind = EventBackward ∨ e.kind = EventRetry

theorem RerunEvent.entered {task : String} {place : Int64} (hev : RerunEvent s e)
    (h : C5Frames.RerunEntry s task place) : C5Frames.EnteredByEvent s e task place := by
  unfold C5Frames.EnteredByEvent
  rcases hev with ⟨hk, hT⟩ | hk | hk | hk | hk | hk <;>
    solve_by_elim (config := { maxDepth := 16 }) [Or.inl, Or.inr, And.intro]

theorem RerunEvent.ofAttestRound
    (h : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff) :
    RerunEvent s e :=
  h.imp id fun h => Or.inr (h.imp id Or.inl)

theorem mem_of_head {l : List Int64} {p : Int64} (h : l.head? = some p) : p ∈ l := by
  cases l with
  | nil => cases h
  | cons a l =>
    simp only [List.head?_cons, Option.some.injEq] at h
    subst h
    exact List.mem_cons_self

theorem Ok.tellMerger {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (tellMerger st ti) := by
  ok_unfold [Workflow.tellMerger]
  repeat' ok_step

/-- S3: a stale step's held start where its agent is busy, at the step's own place (`view`). -/
theorem Ok.holdRerun {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Ok s e A st)
    (ht : C5Frames.Linked s view) (hent : MergeEntered s e view.id view.«at»)
    (hrole : C5Frames.RoleNamed s view.id view.«at» step.role) : Ok s e A (holdRerun st view step claim reason) := by
  unfold Workflow.holdRerun
  dsimp only
  refine ok_moot_waitAgent ?_ ht ?_ hent hrole (Keeps.refl _)
  · split
    · exact ok_write h h.lines id
    · exact h
  · intro o hmo
    simp only [Bool.and_eq_true, beq_iff_eq] at hmo
    exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩

/-- S3: the start of a stale step at its own place: owed, or held where its agent is busy. -/
theorem Ok.rerunStart {st : Stepping} {view : Task} {step : LineStep} {claim reason : String} (h : Ok s e A st)
    (ht : C5Frames.Linked s view) (hstep : step = (stepAt view view.«at»).1)
    (hent : MergeEntered s e view.id view.«at») : Ok s e A (rerunStart st view step claim reason) := by
  unfold Workflow.rerunStart
  split
  · refine Ok.holdRerun h ht hent ?_
    rw [hstep]
    exact C5Frames.role_named ht view.«at»
  · exact Ok.enterReady h ht hstep hent

/-- S3: the first stale step of the task at `ti` runs again at its own place, an entry of the event
(`C5Frames.RerunEntry`); every task is kept. -/
theorem Ok.oweRerun {st : Stepping} {ti : Nat} {why : String} (h : Ok s e A st) (hev : RerunEvent s e) :
    Ok s e A (oweRerun st ti why) := by
  have hlink := C5Frames.linked_getD h.lines ti
  unfold Workflow.oweRerun
  dsimp only
  split
  · exact h
  · rename_i place hhead
    split
    · rename_i hc
      have hs : (stepAt (st.s.tasks.getD ti default) place).2 = true := by
        simp only [Bool.and_eq_true] at hc
        exact hc.1
      have hview : C5Frames.Linked s { st.s.tasks.getD ti default with «at» := place } :=
        C5Frames.linked_of_fields hlink rfl rfl
      refine ok_write (Ok.rerunStart (Ok.forgetRunningAgent h) hview rfl ?_) h.lines id
      intro _
      exact hev.entered (C5Frames.rerunEntry_of_linked hlink hs (Or.inl (mem_of_head hhead)))
    · exact h

/-- S3: after an entry at a merging step, the first stale step runs again and the merger is told. -/
theorem Ok.afterEntry {st : Stepping} {t : Task} {step : LineStep} (h : Ok s e A st) (hev : RerunEvent s e) :
    Ok s e A (afterEntry st t step) := by
  unfold Workflow.afterEntry
  split
  · exact Ok.tellMerger (Ok.oweRerun h hev)
  · exact h

/-- S3: the task at `ti` leaves its reruns. -/
theorem Ok.clearReruns {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (clearReruns st ti) := by
  unfold Workflow.clearReruns
  exact ok_write h (C5Frames.lines_putTask h.lines (C5Frames.linked_reruns (C5Frames.linked_getD h.lines ti) rfl rfl
    (fun p hp => by simp at hp))) id

/-- S3: a stale step passed again at the merge: it leaves the reruns, the next runs, the merger is told. -/
theorem Ok.rerunPassed {st : Stepping} {ti : Nat} {place : Int64} {w : StepRecord} (h : Ok s e A st)
    (hev : RerunEvent s e) : Ok s e A (rerunPassed st ti place w) := by
  have hL : C5Frames.Linked s (Rows.passedRerun st ti) :=
    C5Frames.linked_reruns (C5Frames.linked_getD h.lines ti) rfl rfl (fun p hp => Or.inl (List.mem_of_mem_drop hp))
  have h1 : Ok s e A { st with s.tasks := putTask st.s.tasks ti (Rows.passedRerun st ti) } :=
    ok_write h (C5Frames.lines_putTask h.lines hL) id
  have hE : Ok s e A (Rows.rerunEnded st ti w) := ok_emit' (Ok.forgetRunningAgent h1) rfl
  rw [Rows.rerunPassed_eq]
  split
  · exact h
  · split
    · exact Ok.takeMerge hE hL
    · exact Ok.tellMerger (Ok.oweRerun hE hev)

/-- The task's round cleared (`clearRound`, INFRA-6532 spec R7 revised 2026-12-19). -/
theorem Ok.clearRound {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (clearRound st ti).2 := by
  unfold Workflow.clearRound
  split
  · exact h
  · exact ok_write h
      (C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl)) id

/-- The round obligation of the task at `ti` ends where it is open and the round no longer runs unanswered: its moot is
a `RoundMootOK` (the task an input task, its round not 0), and the task's round is cleared. -/
theorem Ok.endRound {st : Stepping} {ti : Nat} (h : Ok s e A st) (hev : RoundEvent e) : Ok s e A (endRound st ti) := by
  unfold Workflow.endRound
  dsimp only
  split
  · rename_i hg
    have hr0 : (st.s.tasks.getD ti default).round ≠ 0 := by
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hg
      exact hg.1
    obtain ⟨u, hu, hid⟩ : ∃ u ∈ s.tasks, u.id = (st.s.tasks.getD ti default).id := by
      rcases C5Frames.linked_getD h.lines ti with ⟨-, -, h0⟩ | ⟨original, ho, hi, -, -⟩
      · exact absurd h0 hr0
      · exact ⟨original, ho, hi⟩
    have hm := ok_mootEmit (f := { (default : Effect) with
        kind := EffectMoot
        moot := { kind := "round", subject := roundSubject st.s.issue (st.s.tasks.getD ti default).id,
                  episode := (st.s.tasks.getD ti default).round, by_ := Core.NoLongerWanted } }) h rfl
      (Or.inr (Or.inr ⟨rfl, hev, rfl, hr0, u, hu, by
        show roundSubject st.s.issue (st.s.tasks.getD ti default).id = roundSubject s.issue u.id
        rw [h.issue, hid]⟩))
    exact ok_write hm (C5Frames.lines_putTask hm.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD hm.lines ti) rfl rfl)) id
  · exact h

set_option maxHeartbeats 2000000 in
theorem Ok.enter {st : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String} {ended : Notice}
    {fresh : Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t) (hent : MergeEntered s e t.id t.«at»)
    (hpos : StandsIn s st t) (hev : RerunEvent s e) :
    Ok s e A (enter st t movedBack carried reason ended fresh) := by
  ok_unfold [Workflow.enter]
  repeat' ok_entry_step
  all_goals first
    | exact ((Ok.holdsStart (Ok.clearSignOff (Ok.forgetRunningAgent h)) ht).lines)
    | exact C5Frames.linked_getD (Ok.holdsStart (Ok.clearSignOff (Ok.forgetRunningAgent h)) ht).lines _
    | (rw [clearSignOff_tasks, forgetRunningAgent_tasks]; exact h.lines)
    | (rename_i hheld _ _
       unfold MergeEntered
       intro hd
       obtain ⟨j, hti, hjt⟩ := hpos hd
       rw [← forgetRunningAgent_tasks st t.id, ← clearSignOff_tasks (Workflow.forgetRunningAgent st t.id) t] at hti hjt
       obtain ⟨hid, hat⟩ := holdsStart_reload hti hjt (Bool.eq_false_iff.mpr hheld)
       rw [hid, hat]
       exact hent hd)

/-- The task at `ti` of `st` moves on, by the event, to the place after its own: an entry of the event. -/
def MovesOn (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)

/-- The index a task's id finds is still its own once the list's ids are kept. -/
theorem index_kept {l l' : List Task} {i : Nat} (hids : l'.map (·.id) = l.map (·.id))
    (hti : taskIndex l (l.getD i default).id = (i, true)) : taskIndex l' (l'.getD i default).id = (i, true) := by
  rw [SettleFrame.getD_id hids, C5Frames.taskIndex_ids hids]
  exact hti

theorem index_lt {l : List Task} {i : Nat} {id : String} (hti : taskIndex l id = (i, true)) : i < l.length := by
  have := (C5Frames.taskIndex_found (l := l) (id := id) (by rw [hti])).1
  rwa [hti] at this

theorem Ok.moveOnWithApproval {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} {pull : Int64} (h : Ok s e A st) (hmv : MovesOn s e st ti) (hre : RerunEvent s e) :
    Ok s e A (moveOnWithApproval st ti c n w head pull) := by
  have hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) :=
    fun hd => (hmv hd).2
  have hF := (SettleFrame.passAttested_frame st ti).1
  ok_unfold [Workflow.moveOnWithApproval]
  repeat' ok_step2
  all_goals first
    | exact hev
    | exact (Ok.passAttested h hev).lines
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD (Ok.passAttested h hev).lines _) rfl rfl
    | (unfold MergeEntered
       intro hd
       obtain ⟨hti, hE⟩ := hmv hd
       dsimp only
       rw [SettleFrame.getD_id hF.1.2.2.1, C5Reach.passAttested_at st ti (index_lt hti)]
       exact hE)
    | (refine ⟨_, int64_add_one_ne _, ?_⟩
       obtain ⟨hti, hE⟩ := hmv (by assumption)
       try dsimp only
       rw [SettleFrame.getD_id hF.1.2.2.1, C5Reach.passAttested_at st ti (index_lt hti)]
       exact hE)
    | (unfold StandsIn
       intro hd
       obtain ⟨hti, -⟩ := hmv hd
       try dsimp only
       try simp only [C5Reach.mootOwed_tasks]
       exact ⟨ti, stands_put (index_kept hF.1.2.2.1 hti) rfl⟩)

theorem Ok.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ok s e A st)
    (hmv : MovesOn s e st ti) (hre : RerunEvent s e) : Ok s e A (moveOn st ti c n w) :=
  Ok.moveOnWithApproval h hmv hre

/-- The task at the index an id finds is found by its own id, at that index. -/
theorem taskIndex_self {l : List Task} {id : String} (hl : (taskIndex l id).1 < l.length) :
    taskIndex l (l.getD (taskIndex l id).1 default).id = ((taskIndex l id).1, true) := by
  cases hf : (taskIndex l id).2
  · have h0 : (taskIndex l id).1 = 0 := by
      rw [C5Frames.taskIndex_eq] at hf ⊢
      revert hf
      cases l.findIdx? (fun t => t.id == id) <;> simp
    rw [h0] at hl ⊢
    cases l with
    | nil => simp at hl
    | cons x xs =>
      rw [C5Frames.taskIndex_eq]
      simp [List.findIdx?_cons]
  · obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
    rw [hid]
    exact Prod.ext rfl hf

/-- The events whose returns of failed inputs, or whose settle's returns, enter the returned tasks at their last
implementation (`C5Frames.InputReturnEntry`): a taken report, since S3 a widened pull request event (the round's return,
`roundAfter`), and a `Settle`. -/
def ReturnEvent (s : State) (e : Event) : Prop :=
  e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ "" ∨
    e.kind = EventSettle

/-- A return of failed inputs, in a taken report's step or since S3 a widened pull request event's: the inputs it
returns enter where the rule returns them. -/
def InputsReturn (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ Taken s e.report ∨
    e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ "") ∧ st.s.attests = s.attests

/-- An input `returnAttested` enters, or a task a `Settle` returns (`returnLacking`), stands where the rule returns it.
-/
theorem input_entered {input : Task} (hrep : ReturnEvent s e)
    (ha : s.attests = true) (hl : C5Frames.Linked s input) (h0 : lastImplementation input ≠ 0) :
    C5Frames.EnteredByEvent s e input.id (lastImplementation input) := by
  rcases hl with ⟨hl, -⟩ | ⟨original, ho, hid, hline, -, -, -⟩
  · exact absurd (by unfold lastImplementation; simp [hl]) h0
  · have hE : C5Frames.InputReturnEntry s input.id (lastImplementation input) :=
      ⟨ha, original, ho, hid, (lastImplementation_line hline).symm⟩
    rcases hrep with hrep | ⟨hk, hc⟩ | hs
    · exact Or.inl ⟨hrep.1, hrep.2, Or.inr (Or.inl hE)⟩
    · exact Or.inr (Or.inl ⟨hk, Or.inr (Or.inr (Or.inl ⟨hc, hE⟩))⟩)
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, Or.inr (Or.inr (Or.inl hE))⟩))))

theorem ReturnEvent.rerun (h : ReturnEvent s e) : RerunEvent s e :=
  h.imp id fun h => h.imp (·.1) Or.inl

/-- A task written at the first index of its id, which it keeps, stands there. -/
theorem stands_put' {l : List Task} {i : Nat} {x : Task} (hti : taskIndex l (l.getD i default).id = (i, true))
    (hid : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = (i, true) ∧ (l.set i x).getD i default = x :=
  stands_put (hid ▸ hti) hid

/-- The return's search for the start it owed changes only that start's failure. -/
theorem Ok.markAgentWait {q : Stepping} {from_ : Nat} {id : String} {why : FailedInput} (h : Ok s e A q) :
    Ok s e A (markAgentWait q from_ id why) := by
  unfold Workflow.markAgentWait
  refine forIn_inv (Ok s e A) h fun _ _ b hb => ?_
  simp only [markStep]
  split
  · split
    · exact Ok.setAgentWaitFailure hb
    · exact hb
  · exact hb

/-- One failed input's return, its guard known: the input enters at its last implementation. -/
theorem Ok.returnInputStep {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : Ok s e A p) (hrep : C5Frames.DistinctTasks s → ReturnEvent s e ∧ s.attests = true)
    (hre : RerunEvent s e) :
    Ok s e A (returnInputStep p t row carried id) := by
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p t row carried id hc]
    exact h
  have hc' := Bool.of_not_eq_true hc
  have h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0 := by
    intro h0
    rw [h0] at hc'
    simp at hc'
  have hl : (taskIndex p.s.tasks id).1 < p.s.tasks.length := by
    by_cases hn : (taskIndex p.s.tasks id).1 < p.s.tasks.length
    · exact hn
    · exfalso
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none] at h0
      exact h0 (by first | rfl | decide)
  rw [returnInputStep_moved p t row carried id hc']
  simp only [returnedInput]
  repeat' ok_step2
  all_goals first
    | (unfold MergeEntered
       intro hd
       obtain ⟨hr, ha⟩ := hrep hd
       exact input_entered hr ha (C5Frames.linked_of_fields
         (C5Frames.linked_getD h.lines (taskIndex p.s.tasks id).1) rfl rfl (Or.inr rfl)) h0)
    | (refine ⟨lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default), by assumption, ?_⟩
       obtain ⟨hr, ha⟩ := hrep (by assumption)
       exact input_entered hr ha (C5Frames.linked_getD h.lines _) h0)
    | (unfold StandsIn
       intro _
       try dsimp only
       try simp only [C5Reach.leftFrom_tasks]
       exact ⟨_, stands_put' (taskIndex_self hl) rfl⟩)
    | (exfalso; simp_all)

/-- The settle's return of a task to its last implementation, which it has: the task enters there. -/
theorem Ok.returnMoved {p : Stepping} {id : String} {why : FailedInput} (h : Ok s e A p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0)
    (hrep : C5Frames.DistinctTasks s → ReturnEvent s e ∧ s.attests = true) (hre : RerunEvent s e) :
    Ok s e A (returnMoved p id why) := by
  have hl : (taskIndex p.s.tasks id).1 < p.s.tasks.length := by
    by_cases hn : (taskIndex p.s.tasks id).1 < p.s.tasks.length
    · exact hn
    · exfalso
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none] at h0
      exact h0 (by first | rfl | decide)
  unfold Workflow.returnMoved
  simp only [returnedInput]
  repeat' ok_step2
  all_goals first
    | (unfold MergeEntered
       intro hd
       obtain ⟨hr, ha⟩ := hrep hd
       exact input_entered hr ha (C5Frames.linked_of_fields
         (C5Frames.linked_getD h.lines (taskIndex p.s.tasks id).1) rfl rfl (Or.inr rfl)) h0)
    | (refine ⟨lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default), by assumption, ?_⟩
       obtain ⟨hr, ha⟩ := hrep (by assumption)
       exact input_entered hr ha (C5Frames.linked_getD h.lines _) h0)
    | (unfold StandsIn
       intro _
       try dsimp only
       try simp only [C5Reach.leftFrom_tasks]
       exact ⟨_, stands_put' (taskIndex_self hl) rfl⟩)
    | (exfalso; simp_all)

/-- A `Settle`'s last pass: each task it returns enters at its last implementation (`InputReturnEntry`), and each task
it rejoins (LEGION's decision of 2026-12-17 08:05Z) is rejoined as the attestation settle rejoins a task. -/
theorem Ok.returnLacking {st : Stepping} (h : Ok s e A st) (he : e.kind = EventSettle) :
    Ok s e A (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact h
  · rename_i hc
    have hst : st.s.attests = true := by
      revert hc; cases st.s.attests <;> simp
    have hstl : st.s.lingers = false := by
      revert hc; cases st.s.lingers <;> simp
    have hat : s.attests = true := h.settings.1.symm.trans hst
    have hal : s.lingers = false := h.settings.2.symm.trans hstl
    refine forIn_inv (Ok s e A) h fun t _ p hp => ?_
    show Ok s e A (lackingStep st.s t p)
    unfold lackingStep
    split
    · rename_i hcond
      split
      · exact Ok.waitVerifying hp
      have h0 : lastImplementation (lackingTask p t) ≠ 0 := by
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at hcond
        exact hcond.2
      exact Ok.returnMoved hp h0 (fun _ => ⟨Or.inr (Or.inr he), hat⟩) (Or.inr (Or.inr he))
    · split
      · exact Ok.rejoinAttester hp (Or.inr (Or.inl he)) hat hal
      · exact hp

theorem Ok.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ok s e A st)
    (hin : InputsReturn s e st)
    (hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1))
    (hre : RerunEvent s e) :
    Ok s e A (returnAttested st ti c).2 := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  have htells : Ok s e A (failedTells (Workflow.waitAttestation st ti) (st.s.tasks.getD ti default)
      (toldFor st ti)) := by
    unfold failedTells
    exact forIn_inv (Ok s e A) (Ok.waitAttestation h hent) fun _ _ p hp => Ok.tellInputHead hp
  rcases Bool.eq_false_or_eq_true (aTaskVerifies st.s.tasks) with hv | hv
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (Ok s e A) (fun _ _ hp => Ok.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace st ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (Ok s e A) htells fun _ _ p hp =>
      Ok.returnInputStep hp (fun hd => ⟨(hin hd).1.imp id Or.inl, (hin hd).2 ▸ ha⟩) hre

/-- The task at `ti` of `st` returns, by the event, to the place a fail returns it to (`returnPlace`); the event
would also move it on from its place (where an attester's failed inputs return, it waits there for its attestation). -/
def ReturnsTo (s : State) (e : Event) (st : Stepping) (ti : Nat) (rt : Int64) : Prop :=
  C5Frames.DistinctTasks s → ((e.kind = EventReport ∧ Taken s e.report ∨
      e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ "") ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) rt) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)

theorem returnAttested_false {st : Stepping} {ti : Nat} {c : Handoff}
    (h : (returnAttested st ti c).1 = false) : (returnAttested st ti c).2 = st := by
  revert h
  unfold returnAttested
  simp only [Id.run_bind, Id.run_pure]
  split
  · intro _; rfl
  · split
    · intro _; rfl
    · intro h; simp at h

theorem Ok.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hrt : ReturnsTo s e st ti rt) (hre : RerunEvent s e) :
    Ok s e A (returnWork st ti rt c reason n w) := by
  have hin : InputsReturn s e st := fun hd => (hrt hd).1
  have hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) :=
    fun hd => (hrt hd).2.2.2
  have hq := @returnAttested_false st ti c
  cases hra : (Workflow.returnAttested st ti c).1
  · have hq' := hq hra
    ok_unfold [Workflow.returnWork]
    try simp only [hra, hq', Bool.false_eq_true, ↓reduceIte]
    repeat' ok_step2
    all_goals first
      | exact h.lines
      | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines _) rfl rfl
      | (unfold MergeEntered
         intro hd
         obtain ⟨-, -, hE, -⟩ := hrt hd
         exact hE)
      | (refine ⟨returnPlace (st.s.tasks.getD ti default) rt, by assumption, ?_⟩
         exact (hrt (by assumption)).2.2.1)
      | (unfold StandsIn
         intro hd
         obtain ⟨-, hti, -, -⟩ := hrt hd
         try dsimp only
         try simp only [C5Reach.leftFrom_tasks]
         exact ⟨ti, stands_put' hti rfl⟩)
      | (exfalso; simp_all)
  · ok_unfold [Workflow.returnWork]
    try simp only [hra, ↓reduceIte, eq_self_iff_true, ite_true]
    repeat' ok_step2
    all_goals first
      | exact (Ok.returnAttested h hin hent hre).lines
      | exact hin
      | exact hent

theorem returnTarget_congr {a b : Task} (h1 : a.line = b.line) (h2 : a.«at» = b.«at») :
    returnTarget a = returnTarget b := by
  have hs : ∀ p, isStepPlace a p = isStepPlace b p := fun p => by
    unfold isStepPlace stepAt
    rw [h1]
  unfold returnTarget
  simp only [hs, h1, h2]

/-- The task at `ti` of `st` settles its review round by the event: it moves on, or returns where it
returns to by default. Since S3 the event is a taken report or a widened pull request event (`roundAfter`). -/
def SettlesAt (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → ((e.kind = EventReport ∧ Taken s e.report ∨
      e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ "") ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) 0)

/-- `SettlesAt` of a stepping with the same tasks and settings. -/
theorem SettlesAt.same {a b : Stepping} {ti : Nat} (h : SettlesAt s e a ti) (ht : b.s.tasks = a.s.tasks)
    (hat : b.s.attests = a.s.attests) : SettlesAt s e b ti := by
  intro hd
  obtain ⟨⟨hr, ha⟩, hti, hmo, hrt⟩ := h hd
  rw [ht]
  exact ⟨⟨hr, hat.trans ha⟩, hti, hmo, hrt⟩

/-- `SettlesAt` of a stepping whose tasks are `a`'s but for the round of the task at `ti` (`clearRound`). -/
theorem SettlesAt.roundSet {a b : Stepping} {ti : Nat} (h : SettlesAt s e a ti) (hr : RoundSet a.s.tasks b.s.tasks ti)
    (hat : b.s.attests = a.s.attests) : SettlesAt s e b ti := by
  intro hd
  obtain ⟨⟨hrr, ha⟩, hti, hmo, hrt⟩ := h hd
  obtain ⟨y, hy⟩ := hr.getD ti
  rw [hy]
  refine ⟨⟨hrr, hat.trans ha⟩, ?_, hmo, hrt⟩
  rw [C5Frames.taskIndex_ids hr.ids]
  exact hti

/-- A task whose reruns alone were written returns where it did: its id, place and line are kept. -/
theorem ReturnsTo.clearReruns {st : Stepping} {ti : Nat} {rt : Int64} (h : ReturnsTo s e st ti rt) :
    ReturnsTo s e (Workflow.clearReruns st ti) ti rt := by
  intro hd
  obtain ⟨hr, hti, hrt, hmo⟩ := h hd
  have hlt := index_lt hti
  have hget : ((Workflow.clearReruns st ti).s.tasks.getD ti default) =
      { st.s.tasks.getD ti default with reruns := [] } := C5Frames.getD_set_self hlt
  rw [hget]
  refine ⟨hr, (stands_put' (x := { st.s.tasks.getD ti default with reruns := [] }) hti rfl).1, ?_, hmo⟩
  have hrp : returnPlace { st.s.tasks.getD ti default with reruns := [] } rt =
      returnPlace (st.s.tasks.getD ti default) rt := by
    unfold returnPlace
    rw [returnTarget_congr (a := { st.s.tasks.getD ti default with reruns := [] })
      (b := st.s.tasks.getD ti default) rfl rfl]
  rw [hrp]
  exact hrt

/-- The task at `ti`, settled, keeps its id, place and line where only its reruns were written. -/
theorem SettlesAt.clearReruns {st : Stepping} {ti : Nat} (h : SettlesAt s e st ti) :
    ReturnsTo s e (Workflow.clearReruns st ti) ti 0 :=
  ReturnsTo.clearReruns fun hd =>
    let ⟨hr, hti, hmo, hrt⟩ := h hd
    ⟨hr, hti, hrt, hmo⟩

set_option maxHeartbeats 4000000 in
/-- S3: the review round of the task at `ti` settles on `row`, the row of its review step. -/
theorem Ok.settleRound {st : Stepping} {ti : Nat} {row : Row} {by_ : String} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hset : SettlesAt s e st ti) (hre : RerunEvent s e) :
    Ok s e A (settleRound st ti row by_ at' c n w) := by
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have htk : (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by
    rw [hrej.2]
  have hset' : SettlesAt s e (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti :=
    hset.same htk (by rw [hrej.2])
  have hret : ReturnsTo s e (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti 0 := by
    intro hd
    obtain ⟨hr, hti, hmo, hrt⟩ := hset' hd
    exact ⟨hr, hti, hrt, hmo⟩
  have hretc := hset'.clearReruns
  have hreti : ∀ (p : Prop) [Decidable p], ReturnsTo s e (if p then Workflow.clearReruns
      (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti
      else (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2) ti 0 := by
    intro p _
    split
    · exact hretc
    · exact hret
  have hmain : ∀ other b, MovesOn s e (Workflow.tellRejection st (st.s.tasks.getD ti default) row other b) ti := by
    intro other b hd
    obtain ⟨-, hti, hmo, -⟩ := hset hd
    rw [tellRejection_tasks]
    exact ⟨hti, hmo⟩
  have hmv : MovesOn s e (Workflow.approveAttestation st (st.s.tasks.getD ti default) row).2 ti := by
    intro hd
    obtain ⟨-, hti, hmo, -⟩ := hset hd
    rw [happ.2]
    exact ⟨hti, hmo⟩
  ok_unfold [Workflow.settleRound, C5Reach.returnWork_ite]
  repeat' ok_step2
  all_goals first
    | exact hret
    | exact hretc
    | exact @hreti _ _
    | exact hmain _ _
    | exact hmv

/-- Each task the settle can move on is, by the event, to enter the place after its own: the tasks that
run and wait for their attestation, on a plan that attests and does not linger. -/
def SettleOK (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s → (st.s.tasks.map (·.id)).Nodup ∧
    (st.s.attests = true → st.s.lingers = false → ∀ T ∈ st.s.tasks, T.state = TaskRunning →
      T.wait = WaitAttestation → C5Frames.EnteredByEvent s e T.id (T.«at» + 1))

set_option maxHeartbeats 1000000 in
theorem Ok.settlePass {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff) :
    Ok s e A (settlePass st) := by
  unfold Workflow.settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  rename_i hg
  have hg' : st.s.attests = true ∧ st.s.lingers = false := by
    cases ha : st.s.attests <;> cases hl : st.s.lingers <;> simp_all
  have hsa : s.attests = true := h.settings.1.symm.trans hg'.1
  have hsl : s.lingers = false := h.settings.2.symm.trans hg'.2
  have hW := SettleFrame.whole_finishAttested st
  have h0 : SettleFrame.Inv st (Workflow.finishAttested st).s.tasks 0 (Workflow.finishAttested st) := by
    obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
    refine ⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => SettleFrame.DoneOrSame.refl _⟩
    rcases hd j with h | ⟨hp, h⟩
    · exact Or.inl h
    · exact Or.inr (Or.inl ⟨hp, h⟩)
  refine (SettleFrame.forIn_pos (P := fun n x => Ok s e A x ∧ (C5Frames.DistinctTasks s →
    SettleFrame.Inv st (Workflow.finishAttested st).s.tasks n x)) _ _ _ ⟨Ok.finishAttested h, fun _ => h0⟩ ?_).1
  intro n hn x ⟨hx, hxi⟩
  by_cases hd : C5Frames.DistinctTasks s
  · obtain ⟨hN, hwait⟩ := hset hd
    have hxi' := hxi hd
    have hids : (Workflow.finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := hW.1.2.2.1
    have hxl : n < x.s.tasks.length := by
      rw [SettleFrame.length_of_ids hxi'.1.2.2.1, ← SettleFrame.length_of_ids hids]; exact hn
    have hxN : (x.s.tasks.map (·.id)).Nodup := by rw [hxi'.1.2.2.1]; exact hN
    have hti : taskIndex x.s.tasks ((Workflow.finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← SettleFrame.getD_id (hxi'.1.2.2.1.trans hids.symm) n]
      exact SettleFrame.taskIndex_nodup hxN hxl
    have hstl : n < st.s.tasks.length := by rw [← SettleFrame.length_of_ids hids]; exact hn
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · exact ⟨_, rfl, Ok.rejoinAttester hx hev hsa hsl,
        fun _ => SettleFrame.rejoin_step hxi' (fun _ _ _ _ => hW.2 n)⟩
    split
    · exact ⟨_, rfl, hx, fun _ => hxi'.skip⟩
    rename_i hB
    obtain ⟨hr, hw⟩ := SettleFrame.guard_bools hB
    have hS := hW.2
    have hT : (Workflow.finishAttested st).s.tasks.getD n default = st.s.tasks.getD n default := by
      rcases hS n with h0 | ⟨-, h0⟩
      · exact h0
      · rw [h0] at hw; simp [WaitAttestation] at hw
    have hxn : x.s.tasks.getD n default = (Workflow.finishAttested st).s.tasks.getD n default :=
      (hxi'.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact SettleFrame.running_ne_passed)
    have hmv : MovesOn s e x n := by
      intro _
      rw [hxn]
      refine ⟨by rw [← hxn]; exact SettleFrame.taskIndex_nodup hxN hxl, ?_⟩
      rw [hT] at hr hw ⊢
      exact hwait hg'.1 hg'.2 _ (by simp [List.getD_eq_getElem?_getD, hstl]) hr hw
    repeat' split
    all_goals refine ⟨_, rfl, ?_, fun _ => ?_⟩
    all_goals first
      | exact hx
      | exact Ok.rejoinAttester hx hev hsa hsl
      | exact Ok.moveOn hx hmv (RerunEvent.ofAttestRound hev)
      | exact Ok.acceptedMove (Ok.moveOnWithApproval hx hmv (RerunEvent.ofAttestRound hev))
      | exact hxi'.skip
      | exact SettleFrame.rejoin_step hxi' (fun _ _ _ _ => hS n)
      | exact SettleFrame.move_step hxi' hS hxl hxN hr hw _ _ _ (SettleFrame.endingOf_task _ _ _ _ _)
      | exact (SettleFrame.move_step hxi' hS hxl hxN hr hw _ _ _ (SettleFrame.endingOf_task _ _ _ _ _)).acceptedMove
          hxi'.len _ _
  · try dsimp only
    repeat' split
    all_goals refine ⟨_, rfl, ?_, fun hd' => absurd hd' hd⟩
    all_goals first
      | exact hx
      | exact Ok.rejoinAttester hx hev hsa hsl
      | exact Ok.moveOn hx (fun hd' => absurd hd' hd) (RerunEvent.ofAttestRound hev)
      | exact Ok.acceptedMove (Ok.moveOnWithApproval hx (fun hd' => absurd hd' hd) (RerunEvent.ofAttestRound hev))

/-- A task with no line stands in no step. -/
theorem stepAt_nil {t : Task} {p : Int64} (h : t.line = []) : (stepAt t p).2 = false := by
  unfold stepAt
  rw [h]
  split
  · rfl
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, List.length_nil] at hc
    exact absurd (Int64.le_trans (Int64.not_lt.mp hc.1) (Int64.not_lt.mp hc.2)) (by decide)

/-- Each task of `st` that runs and waits for its attestation does so where the event can move it on, on a plan that
attests and does not linger: at the place after its own (`C5Frames.EnteredByEvent`). The attestation pass of each
round of the settle reads it (`SettleOK`). -/
def WaitsEntered (s : State) (e : Event) (st : Stepping) : Prop :=
  s.attests = true → s.lingers = false → ∀ i, i < st.s.tasks.length →
    (st.s.tasks.getD i default).state = TaskRunning → (st.s.tasks.getD i default).wait = WaitAttestation →
    C5Frames.EnteredByEvent s e (st.s.tasks.getD i default).id ((st.s.tasks.getD i default).«at» + 1)

/-- A write that keeps every task but the one at `j` (a frame of it) keeps `WaitsEntered`, where the task at `j` waits
for its attestation only where the event can move it on. -/
theorem WaitsEntered.frame {a b : Stepping} {j : Nat} (h : WaitsEntered s e a) (hF : SettleFrame.Frame j a b)
    (hj : s.attests = true → s.lingers = false → (b.s.tasks.getD j default).state = TaskRunning →
      (b.s.tasks.getD j default).wait = WaitAttestation →
      C5Frames.EnteredByEvent s e (b.s.tasks.getD j default).id ((b.s.tasks.getD j default).«at» + 1)) :
    WaitsEntered s e b := by
  intro ha hl i hi hr hw
  by_cases hij : i = j
  · subst hij; exact hj ha hl hr hw
  · have hia : i < a.s.tasks.length := by rw [← hF.1.length]; exact hi
    rcases hF.2 i hij with he | ⟨-, he⟩
    · rw [he] at hr hw ⊢
      exact h ha hl i hia hr hw
    · rw [he] at hr
      exact absurd hr (by dsimp only; decide)

/-- A write that keeps every task, or makes it done, keeps `WaitsEntered`. -/
theorem WaitsEntered.whole {a b : Stepping} (h : WaitsEntered s e a) (hW : SettleFrame.Whole a b) :
    WaitsEntered s e b := by
  intro ha hl i hi hr hw
  have hia : i < a.s.tasks.length := by rw [← hW.1.length]; exact hi
  rcases hW.2 i with he | ⟨-, he⟩
  · rw [he] at hr hw ⊢
    exact h ha hl i hia hr hw
  · rw [he] at hr
    exact absurd hr (by dsimp only; decide)

/-- The rejoin of the task at `ti`, carried or not, leaves it as it was, waiting for its join, or, while a task verifies,
waiting for that verifying (`waitVerifying`). -/
theorem rejoin_cases (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length) (c : Bool := false) :
    rejoinAttester st ti c = st ∨ ((rejoinAttester st ti c).s.tasks.getD ti default).wait = WaitJoin ∨
      ((rejoinAttester st ti c).s.tasks.getD ti default).wait = WaitVerifying := by
  rcases (SettleFrame.rejoin_frame st ti c).2 with he | ⟨-, -, -, -, he⟩ | ⟨-, -, hw, -⟩
  · exact Or.inl he
  · exact Or.inr (Or.inr (by rw [he]))
  · exact Or.inr (Or.inl (hw hi))

/-- The attestation pass keeps `WaitsEntered`: the finish makes tasks done, a rejoin leaves its task waiting for its
join or for a verifying, and a move leaves its task waiting for its attestation only at the place it stood at
(`SignOffRest.moveOn_waits_at`), where it waited so already. -/
theorem WaitsEntered.settlePass {st : Stepping} (h : WaitsEntered s e st)
    (hN : (st.s.tasks.map (·.id)).Nodup) : WaitsEntered s e (settlePass st) :=
  SignOffRest.settlePass_of (WaitsEntered s e)
    (fun x hx => hx.whole (SettleFrame.whole_finishAttested x))
    (fun x ti b hx hti => by
      rcases rejoin_cases x ti hti b with he | hw | hw
      · rw [he]; exact hx
      all_goals
        refine hx.frame (SettleFrame.rejoin_frame x ti b).1 fun _ _ _ hw' => ?_
        rw [hw] at hw'
        exact absurd hw' (by decide))
    (fun x ti c n w hx hti hNx hr hw _ => by
      have hF := (SettleFrame.moveOn_frame x ti c n w hti hNx).1
      refine hx.frame hF fun ha hl hr' hw' => ?_
      have hat := SignOffRest.moveOn_waits_at hti hNx hr' hw'
      rw [SettleFrame.getD_id hF.1.2.2.1 ti, hat]
      exact hx ha hl ti hti hr hw)
    (fun x p t n hx => by
      intro ha hl i hi hr hw
      rw [acceptedMove_s] at hi hr hw ⊢
      exact hx ha hl i hi hr hw)
    st hN h

/-- The sign-off's move of the task at `ti`, signed off at its owner's acceptance, is an entry of the event at the place
after its own (`C5Frames.SignOffEntry`), at each event whose handler ends in the attestation settle, whose every round
runs the sign-off pass: a taken report, a `Settle` and the sign-off event. -/
theorem signOff_entered {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hsl : s.lingers = false)
    (hok : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.phase = Accepting) :
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) := by
  have hentry : C5Frames.SignOffEntry s (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) := by
    refine ⟨hsl, ?_⟩
    rcases C5Frames.linked_getD h.lines ti with ⟨hl, -⟩ | ⟨original, ho, hi, hline, -, -⟩
    · rw [stepAt_nil hl] at hok
      exact absurd hok (by decide)
    refine ⟨original, ho, hi, ?_⟩
    rw [Int64.add_sub_cancel]
    have hsa : stepAt original (st.s.tasks.getD ti default).«at» =
        stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» := by
      simp only [stepAt, hline]
    rw [hsa]
    exact hph
  rcases hev with ⟨he, hT⟩ | he | he
  · exact Or.inl ⟨he, hT, Or.inr (Or.inr (Or.inr hentry))⟩
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inr (Or.inr (Or.inr hentry))⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inr hentry⟩)))))

/-- The sign-off pass (`settleSignOffs`): each task signed off at its owner's acceptance moves on to the place after
it, an entry of the event (`C5Frames.SignOffEntry`), on a plan whose tree does not linger; the pass keeps every task's
id, and leaves a task waiting for its attestation only at the acceptance it moved it from
(`SignOffRest.moveOn_waits_at`). Where the tree lingers the pass changes nothing. -/
theorem Ok.settleSignOffs {st : Stepping} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hids : C5Frames.DistinctTasks s → st.s.tasks.map (·.id) = s.tasks.map (·.id) ∧ WaitsEntered s e st) :
    Ok s e A (Workflow.settleSignOffs st) ∧ (C5Frames.DistinctTasks s →
      (Workflow.settleSignOffs st).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
        WaitsEntered s e (Workflow.settleSignOffs st)) := by
  by_cases hgl : st.s.lingers = true
  · rw [SignOffRest.settleSignOffs_idle st (by simp [hgl])]
    exact ⟨h, hids⟩
  have hsl : s.lingers = false := h.settings.2.symm.trans (by simpa using hgl)
  by_cases hd : C5Frames.DistinctTasks s
  case neg =>
    exact SignOffRest.settleSignOffs_of
      (fun b => Ok s e A b ∧ (C5Frames.DistinctTasks s → b.s.tasks.map (·.id) = s.tasks.map (·.id) ∧
        WaitsEntered s e b))
      (fun b ti c nt w p t k hb =>
        ⟨Ok.acceptedMove (Ok.moveOn hb.1 (fun hd' => absurd hd' hd) (RerunEvent.ofAttestRound hev)),
          fun hd' => absurd hd' hd⟩) st ⟨h, hids⟩
  case pos =>
    have hN : (st.s.tasks.map (·.id)).Nodup := by rw [(hids hd).1]; exact hd
    refine SignOffRest.settleSignOffs_signed
      (fun b => Ok s e A b ∧ (C5Frames.DistinctTasks s → b.s.tasks.map (·.id) = s.tasks.map (·.id) ∧
        WaitsEntered s e b)) ?_ st hN ⟨h, hids⟩
    rintro b ti t ⟨hb, hbi⟩ hlt hNb hcur hs
    have hstep : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true ∧
        (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).1.phase = Accepting := by
      rw [hcur] at *
      unfold signedOff at hs
      generalize stepAt t t.«at» = q at hs ⊢
      obtain ⟨step, ok⟩ := q
      simp only [Bool.and_eq_true, beq_iff_eq] at hs
      exact ⟨hs.1.1.1.1, hs.1.2⟩
    have hent := signOff_entered hb hev hsl hstep.1 hstep.2
    have hmv : MovesOn s e b ti := fun _ => ⟨C5Frames.taskIndex_nodup hNb hlt, hent⟩
    refine ⟨Ok.acceptedMove (Ok.moveOn hb hmv (RerunEvent.ofAttestRound hev)), fun hd' => ⟨?_, ?_⟩⟩
    · rw [acceptedMove_s]
      exact ((SettleFrame.moveOn_frame b ti _ _ _ hlt hNb).1.1.2.2.1).trans (hbi hd').1
    · have hF := (SettleFrame.moveOn_frame b ti (acceptedReport b.s t) default
        (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» (stepAt t t.«at»).1.role)
          (entryRun b.s.runs t.id t.«at» (stepAt t t.«at»).1.role).1).2 hlt hNb).1
      intro ha hl i hi hr hw
      rw [acceptedMove_s] at hi hr hw ⊢
      refine (hbi hd').2.frame hF (fun _ _ hr' hw' => ?_) ha hl i hi hr hw
      have hat := SignOffRest.moveOn_waits_at hlt hNb hr' hw'
      rw [SettleFrame.getD_id hF.1.2.2.1 ti, hat]
      exact hent

/-- **The settle of the attestations keeps `Ok`**, every task's id, and `WaitsEntered`, at each event whose handler
ends in it (a taken report, a `Settle`, the sign-off event): each round is the owner's sign-off pass, each of whose
moves is a sign-off's entry of the event (`Ok.settleSignOffs`), then the attestation pass (`Ok.settlePass`), each of
whose moves is an entry at the place after a task that waited for its attestation where the event can move it on
(`SettleOK`), and each of whose rejoins is one the event's settle can make (`C5Frames.JoinedByEvent`). The first
round's pass reads the contract its input meets (`hset`); after each pass and each sign-off pass the tasks' ids and
`WaitsEntered` (`hids`, `WaitsEntered.settlePass`) give that contract again. -/
theorem Ok.settleAttestations {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventSignOff)
    (hids : C5Frames.DistinctTasks s → st.s.tasks.map (·.id) = s.tasks.map (·.id) ∧ WaitsEntered s e st) :
    Ok s e A (Workflow.settleAttestations st) ∧ (C5Frames.DistinctTasks s →
      (Workflow.settleAttestations st).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
        WaitsEntered s e (Workflow.settleAttestations st)) := by
  have hsetOf : ∀ x : Stepping, Ok s e A x → (C5Frames.DistinctTasks s →
      x.s.tasks.map (·.id) = s.tasks.map (·.id) ∧ WaitsEntered s e x) → SettleOK s e x := fun x hx hxi hd => by
    obtain ⟨hI, hW⟩ := hxi hd
    refine ⟨by rw [hI]; exact hd, fun ha hl T hT hr hw => ?_⟩
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
    have hg : x.s.tasks.getD i default = x.s.tasks[i] := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    rw [← hg] at hr hw ⊢
    exact hW (hx.settings.1.symm.trans ha) (hx.settings.2.symm.trans hl) i hi hr hw
  have hR := SettleRepeat.settle_inv_of
    (fun b => Ok s e A b ∧ SettleOK s e b ∧ (C5Frames.DistinctTasks s →
      b.s.tasks.map (·.id) = s.tasks.map (·.id) ∧ WaitsEntered s e b))
    (fun x hy => by
      obtain ⟨hx, hsx, hxi⟩ := hy
      have hP := Ok.settlePass hx hsx hev
      have hPi : C5Frames.DistinctTasks s → (Workflow.settlePass x).s.tasks.map (·.id) = s.tasks.map (·.id) ∧
          WaitsEntered s e (Workflow.settlePass x) := fun hd => by
        obtain ⟨hI, hW⟩ := hxi hd
        have hN : (x.s.tasks.map (·.id)).Nodup := by rw [hI]; exact hd
        exact ⟨(SettleFrame.settled_pass x hN).2.2.1.trans hI, hW.settlePass hN⟩
      exact ⟨hP, hsetOf _ hP hPi, hPi⟩)
    (fun x hy => by
      obtain ⟨hS, hSi⟩ := Ok.settleSignOffs hy.1 hev hy.2.2
      exact ⟨hS, hsetOf _ hS hSi, hSi⟩)
    st ⟨h, hset, hids⟩
  exact ⟨hR.1, hR.2.2⟩

/-! ## The reports and their outputs -/

theorem report_cases (s : State) (r : Report) :
    InvalidReturnTo r ∨ NoRun s r ∨ StaleAttempt s r ∨
      (Serves s r ∧
        (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed)) ∨
      AnotherAuthor s r ∨ RunSuperseded s r ∨ StaleEntryAhead s r ∨ StaleEntryBehind s r ∨ StalePlace s r ∨
      (Judged s r ∧ RefusedLater s r) ∨
      Taken s r := by
  by_cases h0 : r.returnTo < 0
  · exact Or.inl h0
  have hF : Fresh s r := Int64.not_lt.mp h0
  have hS : NoRun s r ∨ StaleAttempt s r ∨ Serves s r := by
    by_cases hz : r.serving = 0
    · by_cases ht : (taskIndex s.tasks r.task).2 = true
      · exact Or.inl ⟨hF, hz, ht⟩
      · exact Or.inr (Or.inr ⟨hF, Or.inl ⟨hz, Bool.eq_false_iff.mpr ht⟩⟩)
    · by_cases hg : r.serving ≠ s.generation ∨ r.generation ≠ s.generation
      · exact Or.inr (Or.inl ⟨hF, hz, hg⟩)
      · simp only [not_or, Decidable.not_not] at hg
        exact Or.inr (Or.inr ⟨hF, Or.inr ⟨hz, hg.1, hg.2⟩⟩)
  rcases hS with hS | hS | hS
  · exact Or.inr (Or.inl hS)
  · exact Or.inr (Or.inr (Or.inl hS))
  by_cases hx : r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hS, hx⟩)))
  simp only [not_or, Bool.not_eq_false] at hx
  have hO : OfTask s r := ⟨hS, hx.1, hx.2.1, hx.2.2⟩
  by_cases hw : (Case.task s r).id ≠ "" ∧ Case.worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ Case.worker s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hO, hw⟩))))
  have hwd : (Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r := by
    by_cases h1 : (Case.task s r).id = ""
    · exact Or.inl h1
    by_cases h2 : Case.worker s r = ""
    · exact Or.inr (Or.inl h2)
    by_cases h3 : r.claim = ""
    · exact Or.inr (Or.inr (Or.inl h3))
    exact Or.inr (Or.inr (Or.inr (Classical.byContradiction fun h4 => hw ⟨h1, h2, h3, h4⟩)))
  by_cases hsup : Supersedes s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hO, hwd, hsup⟩)))))
  have hW : OfTheWorker s r := ⟨hO, hwd, hsup⟩
  by_cases h5a : StaleEntryAhead s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h5a))))))
  by_cases h5b : StaleEntryBehind s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h5b)))))))
  by_cases h9 : OtherPlace s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hW, h5a, h5b, h9⟩))))))))
  by_cases hRL : RefusedLater s r
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨⟨hW, h5a, h5b, h9⟩, hRL⟩)))))))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨⟨hW, h5a, h5b, h9⟩, hRL⟩)))))))))

/-! ## The effects of every step -/

theorem ok_init (t : Core.Time) (he : e.kind = EventReport) : Ok s e s.applied { s, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
    by simp [PullAs, EventPull, he, EventReport, EventPullRequest], waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

/-- The pull request the step reads at a pull request event of the issue's own pull request whose cause is not
`review`: the event's. -/
theorem eventPull_own (he : e.kind = EventPullRequest) (ho : State.ownsPullRequest s e.pullRequest.pullRequest = true)
    (hc : e.pullRequest.cause ≠ CauseReview) : EventPull s e = e.pullRequest.pullRequest := by
  simp [EventPull, he, ho, hc]

/-- The task's own pull request as the implementing gate's own event leaves it (`gatePull`) reads as the event's:
the core writes only its approval, why it last reset, the merger's mark and the reviews it consumed. -/
theorem gatePull_pullAs (old : PullRequest) (p : PullRequestEvent) : PullAs (gatePull old p) p.pullRequest := by
  unfold gatePull
  dsimp only
  split
  · split <;> exact ⟨rfl, rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl, rfl⟩

/-- The stepping a pull request event of the issue's own pull request starts from, at the implementing gate's own
event or a change (S3: a cause other than `review`): the input, with a pull request that reads as the event's. -/
theorem ok_initPull (t : Core.Time) (he : e.kind = EventPullRequest)
    (ho : s.ownsPullRequest e.pullRequest.pullRequest = true) (hc : e.pullRequest.cause ≠ CauseReview)
    {pr : PullRequest} (hp : PullAs pr e.pullRequest.pullRequest) :
    Ok s e s.applied { s := { s with pullRequest := pr }, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
    by rw [eventPull_own he ho hc]; exact hp, waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem ok_spend {st : Stepping} {r : Report} (h : Ok s e A st) :
    Ok s e (putApplied st.s.applied { key := r.key, report := r.body }) (spend st r) :=
  ⟨h.issue, h.owner, rfl, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

theorem good_refuse {st : Stepping} {status : Int64} {code w : String} {unspent : Bool} (h : Ok s e A st) :
    Good s e (refuse st status code w unspent).2 := (ok_emit' h rfl).good

theorem good_refuseSpent {st : Stepping} {r : Report} {code w : String} (h : Ok s e A st) :
    Good s e (refuseSpent st r code w).2 := good_refuse (ok_spend h)

theorem good_refShape {t : Core.Time} {r : Report} {out : State × List Effect} (he : e.kind = EventReport) (h : RefShape s t r out) :
    Good s e out.2 := by
  rcases h with ⟨code, w, rfl⟩ | ⟨status, code, w, rfl⟩
  · exact good_refuseSpent (ok_init t he)
  · exact good_refuse (ok_init t he)

theorem paired_closes {issue outcome : String} {L : Core.EffectID} {l : List Owed} :
    Paired s (emitted (closeOf issue outcome) L l) := by
  induction l generalizing L with
  | nil => trivial
  | cons o l ih =>
    simp only [emitted]
    exact paired_cons_plain (by simp only [closeOf]; decide)
      (expects_none (by simp only [closeOf]; decide) (by simp only [closeOf]; decide))
      ih

theorem ok_takenWith {t : Core.Time} {row : Row} (hT : Taken s e.report) (he : e.kind = EventReport) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) (takenWith s t e.report row) := by
  unfold takenWith
  rw [closeOwed_eq]
  refine ⟨rfl, rfl, rfl, ⟨?_, ?_, ?_⟩, ?_, C5Frames.lines_refl s, ?_, waiters_init s _, rfl, ⟨rfl, rfl⟩⟩
  · simp only [List.nil_append]
    exact paired_closes
  · intro f hf _
    simp only [List.nil_append] at hf
    obtain ⟨o, ho, hfo⟩ := mem_emitted hf
    obtain ⟨hol, hm⟩ := List.mem_filter.mp ho
    have hfc : f.close = (closeOf s.issue Core.Advanced o).close := by rw [hfo]
    exact Or.inl ⟨o, hol, by rw [hfc]; rfl, Or.inr ⟨by rw [hfc]; rfl, he, hT, hm⟩⟩
  · intro f hf hk
    simp only [List.nil_append] at hf
    exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
  · intro o ho
    exact Or.inl (List.mem_filter.mp ho).1
  · simp [PullAs, EventPull, he, EventReport, EventPullRequest]

theorem Pre.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (he : e.kind = EventReport)
    (h : C5Reach.Pre s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  induction h with
  | base row h => subst h; exact ok_takenWith hT he
  | keep _ _ _ ih => exact Ok.keepAttestations ih
  | merger _ _ ih => exact Ok.mergerCompleted (ok_update ih ih.lines)
  | plain f hq _ ih => exact ok_emit ih hq
  | rows _ _ ih => exact ok_write ih ih.lines id
  | lateReview _ _ _ _ _ ih => exact Ok.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Ok.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact ok_ite iha ihb

<<<<<<< HEAD
||||||| merged common ancestors
theorem returnTarget_congr {a b : Task} (h1 : a.line = b.line) (h2 : a.«at» = b.«at») :
    returnTarget a = returnTarget b := by
  have hs : ∀ p, isStepPlace a p = isStepPlace b p := fun p => by
    unfold isStepPlace stepAt
    rw [h1]
  unfold returnTarget
  simp only [hs, h1, h2]

=======
theorem returnTarget_congr {a b : Task} (h1 : a.line = b.line) (h2 : a.«at» = b.«at») :
    returnTarget a = returnTarget b := by
  have hs : ∀ p, isStepPlace a p = isStepPlace b p := fun p => by
    unfold isStepPlace stepAt
    rw [h1]
  have hstep : stepAt a a.«at» = stepAt b b.«at» := by
    unfold stepAt
    rw [h1, h2]
  have hselect (last : Bool) (l : List LineStep) (p : Int64) :
      implementationBefore a last l p = implementationBefore b last l p := by
    induction l generalizing p with
    | nil => rfl
    | cons step rest ih => simp only [implementationBefore, h2, hs, ih]
  unfold returnTarget
  rw [hstep, h1, hselect]

>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
/-- The report's own task in a stepping the report reaches before it moves a task: at the first index of
its id, with the input's id, place and line. -/
theorem pre_src {t : Core.Time} {P : Stepping} (hT : Taken s e.report) (hp : C5Reach.Pre s t e.report P)
    (hd : C5Frames.DistinctTasks s) :
    taskIndex P.s.tasks (P.s.tasks.getD (Case.index s e.report) default).id = (Case.index s e.report, true) ∧
    (P.s.tasks.getD (Case.index s e.report) default).id = (Case.task s e.report).id ∧
    (P.s.tasks.getD (Case.index s e.report) default).«at» = (Case.task s e.report).«at» ∧
    (P.s.tasks.getD (Case.index s e.report) default).line = (Case.task s e.report).line := by
  have hk := hp.kept
  have hf := (OfTask.bools hT.1.1.1).2.1
  have hlt := (C5Frames.taskIndex_found hf).1
  obtain ⟨h1, h2, h3⟩ := hk.getD (Case.index s e.report)
  refine ⟨C5Frames.taskIndex_nodup ?_ ?_, h1, h2, h3⟩
  · show (List.map _ _).Nodup
    rw [hk.ids]
    exact hd
  · rw [SettleFrame.length_of_ids hk.ids]
    exact hlt

/-- The report's own task returns, by its report, where rule 17 returns it. -/
theorem pre_returnsTo {t : Core.Time} {P : Stepping} (hT : Taken s e.report) (he : e.kind = EventReport)
    (hp : C5Reach.Pre s t e.report P) : ReturnsTo s e P (Case.index s e.report) e.report.returnTo := by
  intro hd
  obtain ⟨hti, h1, h2, h3⟩ := pre_src hT hp hd
  refine ⟨⟨Or.inl ⟨he, hT⟩, hp.kept.2.1⟩, hti, Or.inl ⟨he, hT, Or.inl ⟨h1, ?_⟩⟩,
    Or.inl ⟨he, hT, Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩⟩
  unfold returnPlace
  dsimp only
  split
  · exact Or.inr (Or.inl rfl)
  · split
    · exact Or.inr (Or.inr (Or.inl (returnTarget_congr h3 h2)))
    · exact Or.inr (Or.inr (Or.inr h2))

theorem ReachAt.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (he : e.kind = EventReport)
    (h : C5Reach.ReachAt s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  induction h with
  | pre hp => exact Pre.ok hT he hp
  | moveOn c n w hp =>
    refine Ok.moveOn (Pre.ok hT he hp) (fun hd => ?_) (Or.inl ⟨he, hT⟩)
    obtain ⟨hti, h1, h2, -⟩ := pre_src hT hp hd
    exact ⟨hti, Or.inl ⟨he, hT, Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩⟩
  | returnWork c reason n w hp =>
    exact Ok.returnWork (Pre.ok hT he hp) (pre_returnsTo hT he hp) (Or.inl ⟨he, hT⟩)
  | settleRound row by_ at' c n w hp =>
    refine Ok.settleRound (Ok.clearRound (Pre.ok hT he hp))
      (SettlesAt.roundSet (fun hd => ?_) (clearRound_tasks _ _) rfl) (Or.inl ⟨he, hT⟩)
    obtain ⟨hti, h1, h2, h3⟩ := pre_src hT hp hd
    refine ⟨⟨Or.inl ⟨he, hT⟩, hp.kept.2.1⟩, hti, Or.inl ⟨he, hT, Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩,
      Or.inl ⟨he, hT, Or.inl ⟨h1, ?_⟩⟩⟩
    unfold returnPlace
    dsimp only
    split
    · rename_i hgt
      exact absurd hgt (by decide)
    · split
      · exact Or.inr (Or.inr (Or.inl (returnTarget_congr h3 h2)))
      · exact Or.inr (Or.inr (Or.inr h2))
  | rerunPassed place w hp => exact Ok.rerunPassed (Pre.ok hT he hp) (Or.inl ⟨he, hT⟩)
  | rerunReturn c reason n w hp =>
    exact Ok.returnWork (Ok.clearReruns (Pre.ok hT he hp)) (pre_returnsTo hT he hp).clearReruns (Or.inl ⟨he, hT⟩)
  | endRound _ ih => exact Ok.endRound ih (Or.inl he)
  | plain f hq _ ih => exact ok_emit ih hq
  | ite _ _ iha ihb =>
    split
    · exact iha ‹_›
    · exact ihb ‹_›

theorem good_servesNoRun {t : Core.Time} {T : Task} {r : Report} (he : e.kind = EventReport) :
    Good s e (servesNoRun { s, effects := [], «at» := t } T r).2 := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact good_refuse (ok_init t he)
  · split
    · exact good_refuse (ok_init t he)
    · exact good_refuse (ok_init t he)

/-- A taken report's output: its report path's stepping, settled, `Ok`. -/
theorem taken_ok (hT : Taken s e.report) (he : e.kind = EventReport) :
    ∃ st, report s e.«at» e.report = ((settleAttestations st).s, (settleAttestations st).effects) ∧
      Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) (settleAttestations st) := by
  obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := e.«at») hT
  have hok := ReachAt.ok hT he hR
  obtain ⟨hw, hids⟩ := C5Reach.ReachAt.reached (s := s) (r := e.report) hT hR
  have hset : SettleOK s e st := fun hd => by
    have hid := hids hd
    simp only [C5Reach.ids] at hid
    refine ⟨by rw [hid]; exact hd, fun ha hl T hT' hs hwt => ?_⟩
    rcases hw T hT' hs hwt with ⟨t0, ht0, hid0, hat, hs0, hw0⟩ | ⟨hid0, hat⟩
    · exact Or.inl ⟨he, hT, Or.inr (Or.inr (Or.inl ⟨hok.settings.1 ▸ ha, hok.settings.2 ▸ hl, t0, ht0, hid0, hs0,
        Or.inl hw0, by rw [hat]⟩))⟩
    · exact Or.inl ⟨he, hT, Or.inl ⟨hid0, Or.inl (by rw [hat])⟩⟩
  refine ⟨st, hout, (Ok.settleAttestations hok hset (Or.inl ⟨he, hT⟩) fun hd => ?_).1⟩
  have hid := hids hd
  simp only [C5Reach.ids] at hid
  refine ⟨by rw [hid]; exact hd, fun ha hl T hT' hs hwt => ?_⟩
  rcases hw T hT' hs hwt with ⟨t0, ht0, hid0, hat, hs0, hw0⟩ | ⟨hid0, hat⟩
  · exact Or.inl ⟨he, hT, Or.inr (Or.inr (Or.inl ⟨hok.settings.1 ▸ ha, hok.settings.2 ▸ hl, t0, ht0, hid0,
      hs0, Or.inl hw0, by rw [hat]⟩))⟩
  · exact Or.inl ⟨he, hT, Or.inl ⟨hid0, Or.inl (by rw [hat])⟩⟩

theorem report_good (he : e.kind = EventReport) : Good s e (report s e.«at» e.report).2 := by
  rcases report_cases s e.report with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact good_refuse (ok_init _ he)
  · rw [report_noRun h]; exact good_servesNoRun he
  · obtain ⟨w, hw⟩ := report_stale (t := e.«at») h
    rw [hw]; exact good_refuseSpent (ok_init _ he)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := e.«at») h
    rw [hw]; exact good_refuseSpent (ok_init _ he)
  · obtain ⟨w, hw⟩ := report_author (t := e.«at») h
    rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨w, hw⟩ := report_superseded (t := e.«at») h
    rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨code, w, hw⟩ := report_ahead (t := e.«at») h
    rw [hw]; exact good_refuse (ok_init _ he)
  · obtain ⟨w, hw⟩ := report_behind (t := e.«at») h
    rw [hw]
    exact good_refuse (ok_ite (ok_ite (ok_resend (ok_init _ he) rfl) (ok_owe (ok_init _ he) (Or.inr rfl) rfl))
      (ok_init _ he))
  · obtain ⟨w, hw⟩ := report_stalePlace (t := e.«at») h
    rw [hw]; exact good_refuse (ok_init _ he)
  · exact good_refShape he (report_later hJ hRL)
  · obtain ⟨st, hout, hok⟩ := taken_ok h he
    rw [hout]
    exact hok.good

/-- A pull request event moves the task it reaches to the place after its own. -/
theorem movesOn_pull (he : e.kind = EventPullRequest) (hown : s.ownsPullRequest e.pullRequest.pullRequest = true)
    (hf : (taskIndex s.tasks e.pullRequest.task).2 = true) (st : Stepping) (ht : st.s.tasks = s.tasks) :
    MovesOn s e st (taskIndex s.tasks e.pullRequest.task).1 := by
  intro _
  rw [ht]
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  refine ⟨?_, Or.inr (Or.inl ⟨he, Or.inl ⟨hown, hf, rfl, Or.inl rfl⟩⟩)⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The held task at `ti` of `st` enters its place again, by the event (a merge's end of its hold): an entry of the
event. -/
def EndsHold (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»

theorem Ok.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Ok s e A st)
    (hen : EndsHold s e st ti) (hre : RerunEvent s e) : Ok s e A (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' ok_step2
  all_goals first
    | exact h.lines
    | exact hre
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines _) rfl rfl
    | (unfold MergeEntered
       intro hd
       obtain ⟨-, hE⟩ := hen hd
       exact hE)
    | (unfold StandsIn
       intro hd
       obtain ⟨hti, -⟩ := hen hd
       exact ⟨ti, stands_put' hti rfl⟩)

/-- The copy's test of a pull request that ends a hold holds only of a merged or closed one. -/
theorem settled_states {pr : PullRequest} {c : String}
    (h : (pr.state == PullRequestClosed || pr.state == PullRequestMerged && c != pr.head) = true) :
    pr.state = PullRequestMerged ∨ pr.state = PullRequestClosed := by
  simp only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
  rcases h with h | ⟨h, -⟩
  · exact Or.inr h
  · exact Or.inl h

/-- A merged or closed pull request's event enters the task it reaches at its own place again. -/
theorem endsHold_pull (he : e.kind = EventPullRequest) (hown : s.ownsPullRequest e.pullRequest.pullRequest = true)
    (hf : (taskIndex s.tasks e.pullRequest.task).2 = true)
    (hm : e.pullRequest.pullRequest.state = PullRequestMerged ∨ e.pullRequest.pullRequest.state = PullRequestClosed)
    (st : Stepping) (ht : st.s.tasks = s.tasks) :
    EndsHold s e st (taskIndex s.tasks e.pullRequest.task).1 := by
  intro _
  rw [ht]
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  refine ⟨?_, Or.inr (Or.inl ⟨he, Or.inl ⟨hown, hf, rfl, Or.inr ⟨hm, rfl⟩⟩⟩)⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The end of a hold as work on main (`applyOnMain`, LEGION 2026-12-18 20:12Z): a move on, then the moved task's
passed head written. -/
theorem Ok.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Ok s e A st) (hmv : MovesOn s e st ti) (hre : RerunEvent s e) :
    Ok s e A (applyOnMain st at' ti c n w head) := by
  have h0 : Ok s e A { st with s.movedAt := at' } := ok_update h h.lines
  have hm : Ok s e A (Workflow.moveOn { st with s.movedAt := at' } ti c n w) := Ok.moveOn h0 hmv hre
  unfold Workflow.applyOnMain
  exact ok_update hm
    (C5Frames.lines_putTask hm.lines (C5Frames.linked_of_fields (C5Frames.linked_getD hm.lines ti) rfl rfl))

<<<<<<< HEAD
set_option maxHeartbeats 4000000 in
/-- The implementing gate's own pull request event, or a change of the pull request at implementing (S3: a cause other
than `review`): the task's own pull request as `gatePull` leaves it, and off implementing the merger told
(`tellMerger`); a merge's end of the hold (`endHold`) and the end of a hold as work on main (`applyOnMain`). -/
theorem good_pullRequestEvent {t : Core.Time} (he : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) : Good s e (pullRequestEvent s t e.pullRequest).2 := by
||||||| merged common ancestors
set_option maxHeartbeats 1000000 in
theorem good_pullRequestEvent {t : Core.Time} (he : e.kind = EventPullRequest) :
    Good s e (pullRequestEvent s t e.pullRequest).2 := by
=======
set_option maxHeartbeats 1000000 in
theorem good_pullRequestEvent {t : Core.Time} (he : e.kind = EventPullRequest) :
    Good s e (pullRequestEvent s t e.pullRequest).2 := by
  have found_of_guard
      (h : ¬ ((!((taskIndex s.tasks e.pullRequest.task).2) ||
        stepsPassed (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default)) = true)) :
      (taskIndex s.tasks e.pullRequest.task).2 = true := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Decidable.not_not] at h
    simpa only [Bool.not_eq_false] using h.1
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run]
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest e.pullRequest }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals (try dsimp only)
  all_goals first
    | (with_reducible exact good_nil)
    | (with_reducible show Good _ _ (moveOn _ _ _ _ _).effects
<<<<<<< HEAD
       exact (Ok.moveOn (ok_update (ok_initPull t he (by simp_all) hc (gatePull_pullAs _ _))
        (C5Frames.lines_refl s)) (movesOn_pull he (by simp_all) (by simp_all) _ rfl) (Or.inr (Or.inl he))).good)
||||||| merged common ancestors
       exact (Ok.moveOn (ok_update (ok_initPull t he (by simp_all)) (C5Frames.lines_refl s))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
=======
       exact (Ok.moveOn (ok_update (ok_initPull t he (by simp_all)) (C5Frames.lines_refl s))
        (movesOn_pull he (by simp_all) (found_of_guard (by assumption)) _ rfl)).good)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    | (with_reducible show Good _ _ (applyOnMain _ _ _ _ _ _ _).effects
<<<<<<< HEAD
       exact (Ok.applyOnMain (ok_initPull t he (by simp_all) hc (gatePull_pullAs _ _))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl) (Or.inr (Or.inl he))).good)
||||||| merged common ancestors
       exact (Ok.applyOnMain (ok_initPull t he (by simp_all))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
=======
       exact (Ok.applyOnMain (ok_initPull t he (by simp_all))
        (movesOn_pull he (by simp_all) (found_of_guard (by assumption)) _ rfl)).good)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    | (with_reducible show Good _ _ (endHold _ _ _ _).effects
<<<<<<< HEAD
       exact (Ok.endHold (ok_initPull t he (by simp_all) hc (gatePull_pullAs _ _))
        (endsHold_pull he (by simp_all) (by simp_all) (settled_states (by assumption)) _ rfl)
        (Or.inr (Or.inl he))).good)
||||||| merged common ancestors
       exact (Ok.endHold (ok_initPull t he (by simp_all))
        (endsHold_pull he (by simp_all) (by simp_all) (settled_states (by assumption)) _ rfl)).good)
=======
       exact (Ok.endHold (ok_initPull t he (by simp_all))
        (endsHold_pull he (by simp_all) (found_of_guard (by assumption)) (settled_states (by assumption)) _ rfl)).good)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    | (with_reducible show Good _ _ (tellPullRequestAtAnotherHead _ _ _ _).effects
       exact (Ok.tellPullRequestAtAnotherHead (ok_initPull t he (by simp_all) hc (gatePull_pullAs _ _))).good)
    | (with_reducible show Good _ _ (tellMerger _ _).effects
       exact (Ok.tellMerger (ok_initPull t he (by simp_all) hc (gatePull_pullAs _ _))).good)
    | exact good_nil
    | exact (ok_initPull t he (by simp_all) hc (gatePull_pullAs _ _)).good

/-! ## S3: the review round on a widened pull request event, and the approval -/

/-- At a widened pull request event, the stepping keeps the input's task ids, and `ti` is the index of the task the
event names. -/
def RoundIds (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventPullRequest ∧ e.pullRequest.cause ≠ "" ∧
    taskIndex s.tasks e.pullRequest.task = (ti, true)) ∧ st.s.tasks.map (·.id) = s.tasks.map (·.id)

theorem RoundIds.same {a b : Stepping} {ti : Nat} (h : RoundIds s e a ti)
    (hids : b.s.tasks.map (·.id) = a.s.tasks.map (·.id)) : RoundIds s e b ti := fun hd =>
  ⟨(h hd).1, hids.trans (h hd).2⟩

/-- The task at `ti` is the one the event names, at the first index of its id, and the event may enter it at any place
(`C5Frames.RoundEntry`). -/
theorem RoundIds.task {st : Stepping} {ti : Nat} (h : RoundIds s e st ti) (hd : C5Frames.DistinctTasks s) :
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
      ∀ place, C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id place := by
  obtain ⟨⟨hk, hc, hti⟩, hids⟩ := h hd
  have hf : (taskIndex s.tasks e.pullRequest.task).2 = true := by rw [hti]
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
  rw [hti] at hid
  have hgid : (st.s.tasks.getD ti default).id = (s.tasks.getD ti default).id := SettleFrame.getD_id hids ti
  refine ⟨?_, fun place => Or.inr (Or.inl ⟨hk, Or.inr (Or.inl ⟨hc, hf, ?_⟩)⟩)⟩
  · rw [hgid, C5Frames.taskIndex_ids hids, hid]
    exact hti
  · rw [hgid, hti]

theorem RoundIds.settlesAt {st : Stepping} {ti : Nat} (h : RoundIds s e st ti) (ha : st.s.attests = s.attests) :
    SettlesAt s e st ti := fun hd =>
  ⟨⟨Or.inr ⟨(h hd).1.1, (h hd).1.2.1⟩, ha⟩, (h.task hd).1, (h.task hd).2 _, (h.task hd).2 _⟩

theorem RoundIds.returnsTo {st : Stepping} {ti : Nat} (h : RoundIds s e st ti) (ha : st.s.attests = s.attests)
    (rt : Int64) : ReturnsTo s e st ti rt := fun hd =>
  ⟨⟨Or.inr ⟨(h hd).1.1, (h hd).1.2.1⟩, ha⟩, (h.task hd).1, (h.task hd).2 _, (h.task hd).2 _⟩

theorem joinReruns_mem {t : Task} {stale : List Int64} {p : Int64} (h : p ∈ joinReruns t stale) :
    p ∈ t.reruns ∨ p ∈ stale := by
  simp only [joinReruns, List.mem_filter] at h
  simpa using h.2

/-- A loop whose passes keep the tasks and the pull request of their stepping keeps them. -/
theorem forIn_keepsTP {α : Type} (l : List α) (init : Stepping × Nat)
    (f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat)))
    (hf : ∀ a b, (Id.run (f a b)).value.1.s.tasks = b.1.s.tasks ∧
      (Id.run (f a b)).value.1.s.pullRequest = b.1.s.pullRequest) :
    (Id.run (forIn l init f)).1.s.tasks = init.1.s.tasks ∧
      (Id.run (forIn l init f)).1.s.pullRequest = init.1.s.pullRequest :=
  forIn_inv (fun b : Stepping × Nat => b.1.s.tasks = init.1.s.tasks ∧ b.1.s.pullRequest = init.1.s.pullRequest)
    ⟨rfl, rfl⟩ fun a _ b hb => ⟨(hf a b).1.trans hb.1, (hf a b).2.trans hb.2⟩

/-- A loop in `Id`, as `dsimp` leaves the copy's loops (no `Id.run`), whose passes keep the tasks keeps them. -/
theorem forIn_tasks {α : Type} {l : List α} {init : Stepping × Nat}
    {f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (hf : ∀ a b, (ForInStep.value (f a b)).1.s.tasks = b.1.s.tasks) :
    (Prod.fst (forIn (m := Id) l init f)).s.tasks = init.1.s.tasks :=
  forIn_inv (fun b : Stepping × Nat => b.1.s.tasks = init.1.s.tasks) rfl fun a _ b hb => (hf a b).trans hb

/-- The task at `ti` keeps its line and the pull request across a loop that keeps tasks and the pull request. -/
theorem loop_frame {α : Type} {l : List α} {init : Stepping × Nat}
    {f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (hf : ∀ a b, (Id.run (f a b)).value.1.s.tasks = b.1.s.tasks ∧
      (Id.run (f a b)).value.1.s.pullRequest = b.1.s.pullRequest)
    {X : Stepping} (hX : init.1.s.tasks = X.s.tasks ∧ init.1.s.pullRequest = X.s.pullRequest) :
    (Id.run (forIn l init f)).1.s.tasks = X.s.tasks ∧ (Id.run (forIn l init f)).1.s.pullRequest = X.s.pullRequest :=
  ⟨(forIn_keepsTP l init f hf).1.trans hX.1, (forIn_keepsTP l init f hf).2.trans hX.2⟩

/-- The steps `stale` an approval move gives `resetApproval` at the task at `ti`: steps a reset makes stale, with the
testing steps, read on a stepping `st` whose tasks are still the input's. One premise, so that `ok_step` leaves it
whole to the caller. -/
def StaleOK (s : State) (st : Stepping) (ti : Nat) (stale : List Int64) : Prop :=
  st.s.tasks = s.tasks ∧ ∀ p ∈ stale, p ∈ stalePlaces st.s (st.s.tasks.getD ti default) true

/-- The stale steps an approval move reads on its own stepping, whose tasks are the input's. -/
theorem staleOK_of {st : Stepping} {ti : Nat} {testing : Bool} (ht : st.s.tasks = s.tasks) :
    StaleOK s st ti (stalePlaces st.s (st.s.tasks.getD ti default) testing) :=
  ⟨ht, fun _ hp => C5Frames.stalePlaces_testing hp⟩

/-- The stale steps of the input task, read on the stepping a loop leaves, across a loop that keeps tasks and the pull
request. -/
theorem stale_loop {α : Type} {l : List α} {init : Stepping × Nat}
    {f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (hf : ∀ a b, (Id.run (f a b)).value.1.s.tasks = b.1.s.tasks ∧
      (Id.run (f a b)).value.1.s.pullRequest = b.1.s.pullRequest)
    {st : Stepping} {ti : Nat} (hi : init.1.s.tasks = st.s.tasks) (htasks : st.s.tasks = s.tasks) :
    StaleOK s (Id.run (forIn l init f)).1 ti
      (stalePlaces (Id.run (forIn l init f)).1.s (st.s.tasks.getD ti default) false) := by
  have e : (Id.run (forIn l init f)).1.s.tasks = st.s.tasks := (forIn_keepsTP l init f hf).1.trans hi
  refine ⟨e.trans htasks, fun p hp => ?_⟩
  rw [e]
  exact C5Frames.stalePlaces_testing hp

/-- The input's tasks, read on the stepping a loop leaves, across a loop that keeps tasks and the pull request. -/
theorem tasks_loop {α : Type} {l : List α} {init : Stepping × Nat}
    {f : α → Stepping × Nat → Id (ForInStep (Stepping × Nat))}
    (hf : ∀ a b, (Id.run (f a b)).value.1.s.tasks = b.1.s.tasks ∧
      (Id.run (f a b)).value.1.s.pullRequest = b.1.s.pullRequest)
    {st : Stepping} (hi : init.1.s.tasks = st.s.tasks) (htasks : st.s.tasks = s.tasks) :
    (Id.run (forIn l init f)).1.s.tasks = s.tasks :=
  ((forIn_keepsTP l init f hf).1.trans hi).trans htasks

theorem decideEach_frame (st : Stepping) (t : Task) (rv : Review) (d : ReviewDecision) (own : Bool) (li : Nat)
    (linked : Bool) (entry : Run) :
    (decideEach st t rv d own li linked entry).s.tasks = st.s.tasks ∧
      (decideEach st t rv d own li linked entry).s.pullRequest = st.s.pullRequest := by
  unfold decideEach
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals
    refine loop_frame (fun a b => ?_) ⟨rfl, rfl⟩
    dsimp only [Id.run, pure, bind]
    split <;> exact ⟨rfl, rfl⟩

theorem startApproval_frame (st : Stepping) (d : ReviewDecision) (rv : Review) :
    (startApproval st d rv).s.tasks = st.s.tasks := by
  unfold startApproval
  dsimp only
  repeat' split
  all_goals rfl

theorem startApproval_attests (st : Stepping) (d : ReviewDecision) (rv : Review) :
    (startApproval st d rv).s.attests = st.s.attests := by
  unfold startApproval
  dsimp only
  repeat' split
  all_goals rfl

theorem resetApproval_ids (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) :
    (resetApproval st ti why stale newCommit).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  rcases Rows.resetApproval_tasks st ti why stale newCommit with hr | hr <;> rw [hr]
  exact C5Reach.ids_put rfl (by first | rfl | simp only [C5Reach.ids])

theorem resetOn_ids (st : Stepping) (ti : Nat) (o : OwnEvent) :
    (resetOn st ti o).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  unfold resetOn
  split
  · dsimp only
    split
    · exact resetApproval_ids _ _ _ _ _
    · split
      · rw [Rows.rerunAgain_tasks]
        exact C5Reach.ids_put rfl (by first | rfl | simp only [C5Reach.ids])
      · rfl
  · rfl

/-- `x` keeps the task ids of `st`. -/
def IdsOf (st x : Stepping) : Prop := x.s.tasks.map (·.id) = st.s.tasks.map (·.id)

/-- `IdsOf` of a stepping a condition chooses, from both choices: no split of the whole goal. -/
theorem idsOf_ite {st a b : Stepping} {c : Prop} [Decidable c] (ha : IdsOf st a) (hb : IdsOf st b) :
    IdsOf st (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A held start withdrawn by a moot that names it and the event that withdraws it. -/
theorem Ok.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ok s e A st)
    (hc : ∃ w, NamesStart s st.effects (st.s.agentWaiters.getD i default).episode
      (agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default)) w ∧ StartWithdrawn s e st.effects w by_) :
    Ok s e A (mootAgentWait st i by_) := by
  refine h.startMoots ((StartMoots.refl st (fun m => m =
    { kind := "start", subject := agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default),
      episode := (st.s.agentWaiters.getD i default).episode, by_ := by_ })).mootAgentWait i by_ rfl) ?_
  intro f _ hf
  obtain ⟨w, hn, hw⟩ := hc
  have hE : ∀ g ∈ st.effects, g ∈ (Workflow.mootAgentWait st i by_).effects := by
    intro g hg
    simp only [Workflow.mootAgentWait, emit_eq, Workflow.removeAgentWait]
    exact List.mem_append_left _ hg
  unfold StartMootOK
  rw [hf]
  exact ⟨rfl, w, hn.mono hE, hw.mono hE⟩


/-- A reset's withdrawal of the held start at index `i`, of the input task `t`, at a place of `t`'s reruns other than
its own, of an episode (`supersedeReruns`, `RerunStartSuperseded`): superseded at the state's generation, run end at a
prior one. -/
theorem ok_moot_rerunWait {st : Stepping} {t : Task} {i : Nat} (h : Ok s e A st) (hev : e.kind = EventPullRequest)
    (ht : t ∈ s.tasks) (hep : (st.s.agentWaiters.getD i default).episode ≠ 0)
    (hw : (st.s.agentWaiters.getD i default).task = t.id ∧ (st.s.agentWaiters.getD i default).place ∈ t.reruns ∧
      (st.s.agentWaiters.getD i default).place ≠ t.«at») :
    Ok s e A (mootAgentWait st i (if (st.s.agentWaiters.getD i default).generation != st.s.generation then
      Core.RunEnd else Core.EntrySuperseded)) := by
  have hmem := waiter_mem hep
  refine Ok.mootAgentWait h ?_
  generalize st.s.agentWaiters.getD i default = w at hep hw hmem ⊢
  have hword : w.generation = s.generation ∧
        (if w.generation != st.s.generation then Core.RunEnd else Core.EntrySuperseded) = Core.EntrySuperseded ∨
      w.generation ≠ s.generation ∧
        (if w.generation != st.s.generation then Core.RunEnd else Core.EntrySuperseded) = Core.RunEnd := by
    rw [h.generation]
    by_cases hg : w.generation = s.generation <;> simp [hg]
  rcases h.waiters w hmem with h0 | ⟨w0, hw0, e1, e2, e3, e4, e5⟩ | hheld
  · exact absurd h0 hep
  · refine ⟨w0, ⟨by rw [e1]; exact hep, Or.inl hw0, e1.symm, ?_⟩,
      Or.inr (Or.inr ⟨⟨hev, t, ht, by rw [e2]; exact hw.1.symm, by rw [e3]; exact hw.2.1, by rw [e3]; exact hw.2.2⟩,
        by rw [e5]; exact hword⟩)⟩
    simp only [agentWaitSubject, startSubject, h.issue, e2, e3, e4]
  · exact ⟨w, ⟨hep, Or.inr hheld, rfl, by simp only [agentWaitSubject, startSubject, h.issue]⟩,
      Or.inr (Or.inr ⟨⟨hev, t, ht, hw.1.symm, hw.2.1, hw.2.2⟩, hword⟩)⟩

/-- A reset's withdrawal of the held starts of `t` at the places of its reruns off its own (`withdrawAgentWaits`):
one with no episode is dropped with no moot, any other mooted as `ok_moot_rerunWait` justifies. -/
theorem Ok.rerunWaits {st : Stepping} {t : Task} (h : Ok s e A st) (hev : e.kind = EventPullRequest)
    (ht : t ∈ s.tasks ∨ t.reruns = []) :
    Ok s e A (withdrawAgentWaits st (fun w => w.task == t.id && t.reruns.contains w.place && w.place != t.«at»)
      Core.EntrySuperseded) := by
  unfold Workflow.withdrawAgentWaits
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  refine forIn_inv (fun b : Stepping × Nat => Ok s e A b.1) h ?_
  intro _ _ b hb
  split
  · exact hb
  · rename_i hc
    simp only [Bool.not_eq_true', Bool.not_eq_false, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq,
      List.contains_iff_mem] at hc
    split
    · exact Ok.removeAgentWait hb
    · rename_i hep
      rcases ht with ht | ht
      · exact ok_moot_rerunWait hb hev ht (by simpa using hep) ⟨hc.1.1, hc.1.2, hc.2⟩
      · rw [ht] at hc
        exact absurd hc.1.2 List.not_mem_nil

/-- A reset withdraws the starts of `t`'s reruns that have not run (`supersedeReruns`), `t` the input task or one with
no reruns. -/
theorem Ok.supersedeReruns {st : Stepping} {t : Task} (h : Ok s e A st) (hev : e.kind = EventPullRequest)
    (ht : t ∈ s.tasks ∨ t.reruns = []) : Ok s e A (supersedeReruns st t) := by
  unfold Workflow.supersedeReruns
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  refine Ok.rerunWaits ?_ hev ht
  refine forIn_inv (fun b : Stepping => Ok s e A b) h ?_
  intro place hp b hb
  rcases ht with ht | ht
  · split
    · rename_i hok
      exact ok_moot_rerunSupersede hb hev ht hp hok rfl
    · exact hb
  · rw [ht] at hp
    exact absurd hp List.not_mem_nil

/-- R13 v117: a reset runs the stale steps again (`rerunAgain`): it withdraws the reruns' unrun starts, joins the stale
steps to the task's reruns, runs the first again where its delivered run does not stand (`C5Frames.RerunEntry`), and
tells the merger. The stale steps are read on the stepping, whose tasks are still the input's. -/
theorem Ok.rerunAgain {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : Ok s e A st) (hev : e.kind = EventPullRequest) (hstale : StaleOK s st ti stale) :
    Ok s e A (rerunAgain st ti why stale newCommit) := by
  have hin : ∀ p ∈ stale, C5Frames.StaleIn s (st.s.tasks.getD ti default).id p := fun p hp => by
    have h' := hstale.2 p hp
    rw [C5Frames.stalePlaces_congr h.settings.1 hstale.1, hstale.1] at h'
    rw [hstale.1]
    exact C5Frames.staleIn_getD h'
  have hlink : C5Frames.Linked s { st.s.tasks.getD ti default with
      reruns := joinReruns (st.s.tasks.getD ti default) stale } :=
    C5Frames.linked_reruns (C5Frames.linked_getD h.lines ti) rfl rfl
      (fun p hp => (joinReruns_mem hp).imp id (hin p))
  have hsup : Ok s e A (Workflow.supersedeReruns st (st.s.tasks.getD ti default)) := by
    refine Ok.supersedeReruns h hev ?_
    by_cases hti : ti < st.s.tasks.length
    · left
      rw [← hstale.1]
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some]
      exact List.getElem_mem hti
    · right
      have hge : st.s.tasks.length ≤ ti := Nat.le_of_not_lt hti
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge, Option.getD_none]
      rfl
  unfold Workflow.rerunAgain
  dsimp only
  generalize Workflow.supersedeReruns st (st.s.tasks.getD ti default) = S at hsup
  repeat' ok_step
  all_goals first
    | exact hsup
    | exact hlink
    | exact hev
    | exact Or.inr rfl
    | exact Or.inr (Or.inl hev)

/-- R13 v117: the approval resets, and where the task stands at its merge the stale steps run again (`rerunAgain`; Go
095e77b9). -/
theorem Ok.resetApproval {st : Stepping} {ti : Nat} {why : String} {stale : List Int64} {newCommit : Bool}
    (h : Ok s e A st) (hev : e.kind = EventPullRequest) (hstale : StaleOK s st ti stale) :
    Ok s e A (resetApproval st ti why stale newCommit) := by
  unfold Workflow.resetApproval
  split
  · exact h
  · dsimp only
    split
    · refine Ok.rerunAgain (ok_write h h.lines fun hp => hp) hev ⟨hstale.1, fun p hp => ?_⟩
      exact hstale.2 p hp
    · exact ok_write h h.lines fun hp => hp

/-- R13 v117: a reset event resets the approval, or, where it reads no, runs the stale steps again at a new commit at
the merge, with the stale steps read on the input's tasks; any other event changes nothing. -/
theorem Ok.resetOn {st : Stepping} {ti : Nat} {o : OwnEvent} (h : Ok s e A st) (hev : e.kind = EventPullRequest)
    (htasks : st.s.tasks = s.tasks) : Ok s e A (resetOn st ti o) := by
  unfold Workflow.resetOn
  split
  · dsimp only
    split
    · exact Ok.resetApproval h hev (staleOK_of htasks)
    · split
      · exact Ok.rerunAgain h hev (staleOK_of htasks)
      · exact h
  · exact h



/-- A1, A5(d), R13 v117: the approval a deciding review sets or resets. -/
theorem Ok.startApproval {st : Stepping} {d : ReviewDecision} {rv : Review} (h : Ok s e A st) :
    Ok s e A (startApproval st d rv) := by
  ok_unfold [Workflow.startApproval]
  repeat' ok_step
  all_goals first
    | exact h
    | exact h.lines

/-- R27: the decision of a review is written on each pull request of the round it decides. -/
theorem Ok.decideEach {st : Stepping} {t : Task} {rv : Review} {d : ReviewDecision} {own : Bool} {li : Nat}
    {linked : Bool} {entry : Run} (h : Ok s e A st) : Ok s e A (decideEach st t rv d own li linked entry) := by
  ok_unfold [Workflow.decideEach]
  repeat' ok_step

set_option maxHeartbeats 4000000 in
/-- Q5, A1, A5(c), A5(d), N8, R13 v117: the review event. A dismissal resets the approval; a request for changes after
the round resets it, and at the merge returns the task (`C5Frames.RoundEntry`). -/
theorem Ok.reviewOn {st : Stepping} {ti : Nat} {rv : Review} (h : Ok s e A st) (hev : e.kind = EventPullRequest)
    (hr : RoundIds s e st ti) (hre : RerunEvent s e)
    (htasks : st.s.tasks = s.tasks := by rfl) : Ok s e A (reviewOn st ti rv) := by
  have hret : ∀ x : Stepping, x.s.tasks = st.s.tasks → x.s.attests = s.attests →
      ReturnsTo s e (Workflow.clearReruns x ti) ti 0 := fun x hx ha =>
    ((hr.same (by rw [hx])).returnsTo ha 0).clearReruns
  ok_unfold [Workflow.reviewOn]
  repeat' ok_step
  all_goals first
    | exact hev
    | exact Or.inl rfl
    | exact Or.inr rfl
    | exact stale_loop (st := st) (fun a b => by
        dsimp only [Id.run, pure, bind]; first | exact ⟨rfl, rfl⟩ | (split <;> exact ⟨rfl, rfl⟩))
        (by first | rfl | (split <;> rfl)) htasks
    | exact tasks_loop (st := st) (fun a b => by
        dsimp only [Id.run, pure, bind]; first | exact ⟨rfl, rfl⟩ | (split <;> exact ⟨rfl, rfl⟩))
        (by first | rfl | (split <;> rfl)) htasks
    | exact htasks
    | (split
       all_goals first | exact h.lines | exact htasks)
    | (refine hret _ ?_ (by
        first
          | exact h.settings.1
          | (rw [startApproval_attests]; first | exact h.settings.1 | (split <;> exact h.settings.1)))
       first
         | exact startApproval_frame _ _ _
         | (rw [startApproval_frame]; rfl)
         | (rw [startApproval_frame]; split <;> rfl))

/-- A change of the task's own pull request, which takes the place of the state's (its approval, why it last reset, the
merger's mark and its seen reviews kept), resets its approval on a reset event and tells the merger; a linked one takes
its place among `linked`. -/
theorem ok_changeOn {t : Core.Time} {ti : Nat} (he : e.kind = EventPullRequest)
    (hc : e.pullRequest.cause ≠ CauseReview) :
    Ok s e s.applied (changeOn { s, effects := [], «at» := t } ti e.pullRequest) := by
  unfold Workflow.changeOn
  dsimp only [Id.run, pure, bind]
  split
  · rename_i hown
    exact Ok.tellMerger (Ok.resetOn (ok_initPull t he hown hc ⟨rfl, rfl, rfl, rfl⟩) he rfl)
  · have h0 : Ok s e s.applied { s, effects := [], «at» := t } :=
      ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
        by simp_all [PullAs, EventPull], waiters_init s [], rfl, ⟨rfl, rfl⟩⟩
    repeat' (with_reducible apply ok_ite)
    all_goals first
      | exact h0
      | exact ok_write h0 h0.lines id

theorem changeOn_ids (st : Stepping) (ti : Nat) (p : PullRequestEvent) :
    (changeOn st ti p).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  unfold changeOn
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | rfl
    | (rw [Rows.tellMerger_tasks]; exact resetOn_ids _ _ _)

theorem reviewOn_ids (st : Stepping) (ti : Nat) (rv : Review) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hti : ti < st.s.tasks.length) : (reviewOn st ti rv).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  have hret : ∀ (Y : Stepping) (d : ReviewDecision) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
      (w : StepRecord), Y.s.tasks = st.s.tasks →
      IdsOf st (returnWork (clearReruns (startApproval Y d rv) ti) ti rt c reason n w) := by
    intro Y d rt c reason n w hY
    have h1 : C5Reach.ids (clearReruns (startApproval Y d rv) ti).s.tasks = C5Reach.ids st.s.tasks := by
      rw [C5Reach.ids_clearReruns, startApproval_frame, hY]
    have hl : ti < (clearReruns (startApproval Y d rv) ti).s.tasks.length := by
      rw [C5Reach.clearReruns_length, startApproval_frame, hY]; exact hti
    exact (C5Reach.ids_returnWork _ _ _ _ _ _ _ (by rw [h1]; exact hN) hl).trans h1
  show IdsOf st (reviewOn st ti rv)
  unfold reviewOn
  dsimp only [Id.run, pure, bind]
  repeat' (with_reducible apply idsOf_ite)
  all_goals first
    | with_reducible exact (hret _ _ _ _ _ _ _
        (by first | rfl | (simp only [Rows.ite_s_tasks, ite_self]) | (split <;> rfl)))
    | (unfold IdsOf
       first
         | with_reducible rfl
         | (simp only [Rows.ite_s_tasks, ite_self]; done)
         | (rw [resetOn_ids]
            first
              | rfl
              | (split <;> rfl)
              | (congr 1
                 refine (forIn_tasks ?_).trans ?_
                 · intro a b; (try dsimp only [Id.run, pure, bind]); first | rfl | (split <;> rfl)
                 · first | rfl | (split <;> rfl)))
         | (congr 1
            refine (forIn_tasks ?_).trans ?_
            · intro a b; (try dsimp only [Id.run, pure, bind]); first | rfl | (split <;> rfl)
            · first | rfl | (split <;> rfl))
         | ((rw [startApproval_frame, (decideEach_frame _ _ _ _ _ _ _ _).1]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl))
         | ((rw [(decideEach_frame _ _ _ _ _ _ _ _).1]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl))
         | ((rw [tellRejection_tasks]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl))
         | ((rw [tellRejection_tasks, startApproval_frame]) <;>
             first | rfl | (simp only [Rows.ite_s_tasks, ite_self]; done) | (split <;> rfl)))

set_option maxHeartbeats 2000000 in
/-- The round of the task at `ti` settles where it stands (`roundAfter`), and its read of GitHub's merge state
follows. -/
theorem Ok.roundAfter {st : Stepping} {ti : Nat} {by_ : String} (h : Ok s e A st) (hr : RoundIds s e st ti)
    (hev : e.kind = EventPullRequest) : Ok s e A (roundAfter st ti by_) := by
  ok_unfold [Workflow.roundAfter]
  repeat' ok_step
  all_goals first
    | exact (Or.inr (Or.inl hev) : RoundEvent e)
    | exact Or.inr (Or.inl hev)
    | exact hr.settlesAt h.settings.1
    | (split
       · exact hr.settlesAt h.settings.1
       · exact hr.settlesAt h.settings.1)

/-- S3: the widened `pull_request` event: nothing at a fact only the round reads where no round stands or is held
(`roundOnly`), the gate's own at implementing, else the review event or the change, then the round, which a passed task
on main skips (`roundEvent`'s guard, LEGION 2026-12-17 22:52Z). -/
theorem good_roundEvent {t : Core.Time} (he : e.kind = EventPullRequest) (hc : e.pullRequest.cause ≠ "") :
    Good s e (roundEvent s t e.pullRequest).2 := by
  unfold roundEvent
  dsimp only [Id.run, pure, bind]
  split
  · exact good_nil
  · rename_i hfound
    have hf : (taskIndex s.tasks e.pullRequest.task).2 = true := by simpa using hfound
    split
    · exact good_nil
    split
    · rename_i himp
      refine good_pullRequestEvent he ?_
      simp only [Bool.and_eq_true, bne_iff_ne, ne_eq] at himp
      exact himp.2
    · have hr0 : RoundIds s e { s, effects := [], «at» := t } (taskIndex s.tasks e.pullRequest.task).1 :=
        fun _ => ⟨⟨he, hc, Prod.ext rfl hf⟩, rfl⟩
      have hpr : e.pullRequest.cause = CauseReview → Ok s e s.applied { s, effects := [], «at» := t } := fun h1 =>
        ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
          by simp [PullAs, EventPull, h1], waiters_init s [], rfl, ⟨rfl, rfl⟩⟩
      have hguard : ∀ {X : Stepping} {c : Prop} [Decidable c] {by_ : String}, Ok s e s.applied X →
          RoundIds s e X (taskIndex s.tasks e.pullRequest.task).1 →
          Ok s e s.applied (if c then X else roundAfter X (taskIndex s.tasks e.pullRequest.task).1 by_) :=
        fun hX hR => by
          split
          · exact hX
          · exact Ok.roundAfter hX hR he
      refine (hguard ?_ ?_).good
      · split
        · rename_i hcr
          exact Ok.reviewOn (hpr (by simpa using hcr)) he hr0 (Or.inr (Or.inl he))
        · rename_i hcr
          exact ok_changeOn he (by simpa using hcr)
      · intro hd
        refine ⟨(hr0 hd).1, ?_⟩
        have hti := (C5Frames.taskIndex_found hf).1
        split
        · exact reviewOn_ids _ _ _ hd hti
        · exact changeOn_ids _ _ _

/-! ## The held starts' events -/

theorem ok_initAt (t : Core.Time) (he : e.kind ≠ EventPullRequest) :
    Ok s e s.applied { s, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s, by simp [PullAs, EventPull, he],
    waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem invalidAgentWait_congr {s1 s2 : State} (hg : s1.generation = s2.generation) (ht : s1.tasks = s2.tasks)
    (ho : s1.ownArchitect = s2.ownArchitect) (w : AgentWaiter) : invalidAgentWait s1 w = invalidAgentWait s2 w := by
  unfold invalidAgentWait claimOf
  simp only [hg, ht, ho]

/-- With distinct task ids, the held start `w` is stale by `by_` (`staleWait`) exactly where doc.go's
reading over any task with the start's id gives `by_`: a prior generation's by `RunEnd`; else no such
task, by `TaskWithdrawn`; else that task no longer waiting for an agent at the start's place, by
`EntrySuperseded`; or its step there no longer wanting the start, by `NoLongerWanted`. No reading stops a task
(`NoStop`).
With two tasks of one id the readings differ, as `staleWait` reads the first. -/
theorem staleWait_iff (s : State) (w : AgentWaiter) (by_ : Core.Withdrawal) (hd : C5Frames.DistinctTasks s) :
    (by_ ≠ "" ∧ staleWait s w = by_) ↔
      (w.generation ≠ s.generation ∧ by_ = Core.RunEnd ∨
       w.generation = s.generation ∧
        ((∀ t ∈ s.tasks, t.id ≠ w.task) ∧ by_ = Core.TaskWithdrawn ∨
         ∃ t ∈ s.tasks, t.id = w.task ∧
           (¬ KeepsWaitAt t w.place ∧ by_ = Core.EntrySuperseded ∨
            KeepsWaitAt t w.place ∧ ¬ WantsWait s t w ∧ by_ = Core.NoLongerWanted))) := by
  unfold staleWait
  by_cases hg : w.generation = s.generation
  · rw [ite_eq_right (not_not_intro hg)]
    cases hf : taskWithId s w.task with
    | none =>
      have hnone : ∀ t ∈ s.tasks, t.id ≠ w.task := fun t ht hid => by
        have := List.find?_eq_none.mp hf t ht
        simp [hid] at this
      constructor
      · rintro ⟨-, rfl⟩
        exact Or.inr ⟨hg, Or.inl ⟨hnone, rfl⟩⟩
      · rintro (⟨h, -⟩ | ⟨-, ⟨-, rfl⟩ | ⟨t, ht, hid, -⟩⟩)
        · exact absurd hg h
        · exact ⟨by decide, rfl⟩
        · exact absurd hid (hnone t ht)
    | some T =>
      have hT : T ∈ s.tasks := List.mem_of_find?_eq_some hf
      have hTid : T.id = w.task := by simpa using List.find?_some hf
      dsimp only
      constructor
      · rintro ⟨hne, hb⟩
        refine Or.inr ⟨hg, Or.inr ⟨T, hT, hTid, ?_⟩⟩
        by_cases hk : KeepsWaitAt T w.place
        · rw [ite_eq_right (not_not_intro hk)] at hb
          by_cases hw : WantsWait s T w
          · rw [ite_eq_right (not_not_intro hw)] at hb
            exact absurd hb.symm hne
          · rw [ite_eq_left hw] at hb
            exact Or.inr ⟨hk, hw, hb.symm⟩
        · rw [ite_eq_left hk] at hb
          exact Or.inl ⟨hk, hb.symm⟩
      · rintro (⟨h, -⟩ | ⟨-, ⟨hall, -⟩ | ⟨t, ht, hid, hc⟩⟩)
        · exact absurd hg h
        · exact absurd hTid (hall T hT)
        obtain rfl := C5Frames.eq_of_ids_nodup hd ht hT (hid.trans hTid.symm)
        rcases hc with ⟨hk, rfl⟩ | ⟨hk, hw, rfl⟩
        · exact ⟨by decide, by rw [ite_eq_left hk]⟩
        · exact ⟨by decide, by rw [ite_eq_right (not_not_intro hk), ite_eq_left hw]⟩
  · rw [ite_eq_left hg]
    constructor
    · rintro ⟨-, rfl⟩
      exact Or.inl ⟨hg, rfl⟩
    · rintro (⟨-, rfl⟩ | ⟨h, -⟩)
      · exact ⟨by decide, rfl⟩
      · exact absurd h hg

theorem ok_startClose {st : Stepping} {f : Effect} (h : Ok s e A st) (hk : f.kind = EffectClose)
    (hc : StartCloseOK s e st.effects f) : Ok s e A (emit st f).2 :=
  ok_closeEmit h hk (Or.inr hc)

/-- What the reconciling pass of `agentAvailable` keeps: an `Ok` stepping that holds only the input's
held starts, with the input's tasks and own architect. -/
def ReconcileInv (s : State) (e : Event) (b : Stepping × Nat) : Prop :=
  Ok s e s.applied b.1 ∧ (∀ w ∈ b.1.s.agentWaiters, w ∈ s.agentWaiters) ∧ b.1.s.tasks = s.tasks ∧
    b.1.s.ownArchitect = s.ownArchitect

theorem id_bind {α β : Type} (x : Id α) (f : α → Id β) : x >>= f = f x := rfl

theorem invalidAgentWait_found {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (taskIndex s.tasks w.task).2 = true := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  cases hf : (taskIndex s.tasks w.task).2
  · simp only [hf, Bool.not_false, ↓reduceIte] at h
    split at h <;> exact absurd h (by decide)
  · rfl

/-- A wait `invalidAgentWait` keeps stands at its task's place, but for a stale step's held start at the merge
(`rerunWaits`, S3), keyed to the step's own place. -/
theorem invalidAgentWait_at {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hr : rerunWaits (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  split at h
  · exact absurd h (by decide)
  · next hw =>
    simp only [imp_false, Bool.not_eq_false, Bool.not_eq_true', Bool.not_eq_false', Bool.or_eq_true, Bool.and_eq_true,
      beq_iff_eq] at hw
    rcases hw with ⟨-, hat⟩ | hr'
    · exact hat
    · simp_all

/-- `holdsStart` that holds nothing keeps the id, line and place of the task at `t`'s index. -/
theorem holdsStart_task {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {reason : String} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti)
    (hat : (st.s.tasks.getD ti default).id = t.id ∧ (st.s.tasks.getD ti default).line = t.line ∧
      (st.s.tasks.getD ti default).«at» = t.«at»)
    (hf : (holdsStart st t mb c n reason).1 = false) :
    ((holdsStart st t mb c n reason).2.s.tasks.getD ti default).id = t.id ∧
      ((holdsStart st t mb c n reason).2.s.tasks.getD ti default).line = t.line ∧
      ((holdsStart st t mb c n reason).2.s.tasks.getD ti default).«at» = t.«at» := by
  unfold holdsStart at hf ⊢
  simp only [Id.run] at hf ⊢
  split
  · next h1 => simp [h1] at hf
  next h1 =>
  split
  · next h2 => simp [h1, h2] at hf
  next h2 =>
  split
  · rw [hti]
    show ((st.s.tasks.set ti _).getD ti default).id = t.id ∧ ((st.s.tasks.set ti _).getD ti default).line = t.line ∧
      ((st.s.tasks.set ti _).getD ti default).«at» = t.«at»
    by_cases hlt : ti < st.s.tasks.length
    · rw [C5Frames.getD_set_self hlt]
      exact ⟨rfl, rfl, rfl⟩
    · rw [List.set_eq_of_length_le (Nat.le_of_not_gt hlt)]
      exact hat
  · exact hat

/-- What the starting pass of `agentAvailable` keeps: an `Ok` stepping that holds only the input's held
starts. -/
def StartInv (s : State) (e : Event) (b : Stepping × Nat) : Prop :=
  Ok s e s.applied b.1 ∧ ∀ w ∈ b.1.s.agentWaiters, w ∈ s.agentWaiters

set_option maxHeartbeats 2000000 in
/-- One start pass (`startPass`) keeps `StartInv`, where the event can start each held start the pass may start
(`hstart`); every pass of `startPasses` does (`StartPasses.startPasses_induct`). -/
theorem startInv_startPass {generation : Int64} {point : Option WorkPoint} {st : Stepping}
    (hstart : ∀ episode subject, episode ≠ 0 →
      point.any (fun p => p.episode != episode || p.subject != subject) = false → StartsAt s e episode subject)
    (h : StartInv s e (st, 0)) : StartInv s e (startPass st generation point, 0) := by
  unfold startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  refine forIn_inv (StartInv s e) h ?_
  intro _ _ b hb
  start_pass

/-- The start passes of `agentAvailable` (`startPasses`) keep `StartInv`. -/
theorem startInv_startPasses {generation : Int64} {point : Option WorkPoint} {n : Nat} {st : Stepping}
    (hstart : ∀ episode subject, episode ≠ 0 →
      point.any (fun p => p.episode != episode || p.subject != subject) = false → StartsAt s e episode subject)
    (h : StartInv s e (st, 0)) : StartInv s e (startPasses generation point n st, 0) :=
  StartPasses.startPasses_induct (P := fun y => StartInv s e (y, 0)) generation point
    (fun _ hy => startInv_startPass hstart hy) n st h

set_option maxHeartbeats 2000000 in
/-- `agentAvailable` moots each stale held start by its word at an agent-available fact (`hrec`), and
closes an open held start only where its event can start it (`hpt`). -/
theorem good_agentAvailable {at_ : Core.Time} {generation : Int64} {point : Option WorkPoint}
    (he : e.kind ≠ EventPullRequest)
    (hrec : point = none → generation = s.generation →
      e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation)
    (hpt : generation = s.generation → ∀ episode subject, episode ≠ 0 →
      point.any (fun p => p.episode != episode || p.subject != subject) = false → StartsAt s e episode subject) :
    Good s e (agentAvailable s at_ generation point).2 := by
  unfold agentAvailable
  split
  · exact good_nil
  · rename_i hg
    have hg' : generation = s.generation := by simpa using hg
    have hstart := hpt hg'
    have hinit : ReconcileInv s e ({ s, effects := [], «at» := at_ }, 0) := ⟨ok_initAt at_ he, fun _ h => h, rfl, rfl⟩
    simp only [Id.run_bind, id_bind, id_pure, id_run]
    split
    · next hnone =>
      have hrec' := hrec (Option.isNone_iff_eq_none.mp hnone) hg'
      split
      · refine (forIn_inv (ReconcileInv s e) hinit ?_).1.good
        intro _ _ b hb
        reconcile_pass
      · refine (startInv_startPasses hstart ?_).1.good
        refine ⟨(forIn_inv (ReconcileInv s e) hinit ?_).1, (forIn_inv (ReconcileInv s e) hinit ?_).2.1⟩
        all_goals
          intro _ _ b hb
          reconcile_pass
    · split
      · exact (ok_initAt at_ he).good
      · exact (startInv_startPasses hstart ⟨ok_initAt at_ he, fun _ h => h⟩).1.good

/-! ## The settles and the hand-off of a busy agent's start -/

/-- A predicate every pass of a loop over a range keeps holds of what the loop hands back. -/
theorem forIn_range_inv {β : Type} (P : β → Prop) {n : Nat} {init : β} {f : Nat → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ i b, P b → P (Id.run (f i b)).value) : P (Id.run (forIn [:n] init f)) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact forIn_inv P h0 fun a _ b hb => hf a b hb

/-- The `end_step` a settle emits for a run it ends, `stopped`. -/
def runEnd (r : OpenRun) : Effect :=
  { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
      result := ResultStopped, generation := r.generation } }

/-- A settle's end of one run: each task still owed for it withdrawn as run end, then its `end_step`. -/
theorem ok_endRun {st : Stepping} {r : OpenRun} (h : Ok s e A st)
    (he : e.kind = EventSettle ∨ e.kind = EventSettleStart) (hr : r.entry > 0) :
    Ok s e A (emit (mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd)
      (runEnd r)).2 := by
  refine ok_of_block (m := fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) (by_ := Core.RunEnd)
    (tail := [?j]) h ?hi ?ho ?ha ?heff ?howed ?hp ?hk ?hw ?hlines
    (by simpa only [emit_eq, mootOwed_eq] using h.pull) (WaitersFrom.of_eq (by simp only [emit_eq, mootOwed_eq]))
    (by simpa only [emit_eq, mootOwed_eq] using h.generation) (by simpa only [emit_eq, mootOwed_eq] using h.settings)
  case heff =>
    simp only [emit_eq, mootOwed_eq, List.append_assoc]
    rfl
  case hi => simp only [emit_eq, mootOwed_eq, h.issue]
  case ho => simp only [emit_eq, mootOwed_eq, h.owner]
  case ha => simp only [emit_eq, mootOwed_eq, h.applied]
  case howed =>
    intro o hoo
    simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
    exact Or.inl hoo.1
  case hp =>
    exact paired_cons_plain (show EffectEndStep ≠ EffectOpen by decide)
      (expects_none (show ¬ (EffectEndStep = EffectOweTask ∨ EffectEndStep = EffectOweEntry) by decide)
        (show EffectEndStep ≠ EffectAwaitAgent by decide)) trivial
  case hk =>
    intro f hf
    simp only [List.mem_singleton] at hf
    subst hf
    exact ⟨show EffectEndStep ≠ EffectClose by decide, show EffectEndStep ≠ EffectMoot by decide⟩
  case hw =>
    intro o _ hmo
    simp only [Bool.and_eq_true, beq_iff_eq] at hmo
    exact Or.inr (Or.inl ⟨rfl, he, by rw [hmo.2]; exact hr, _, List.mem_singleton_self _, rfl, rfl,
      hmo.1.1.symm, hmo.1.2.symm, hmo.2.symm⟩)
  case hlines =>
    simp only [emit_eq, mootOwed_eq]
    exact h.lines

theorem ok_setOpenRuns {x : Stepping} {l : List OpenRun} (h : Ok s e A x) :
    Ok s e A { x with s.openRuns := l } :=
  ⟨h.issue, h.owner, h.applied, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

/-- A lost worker's point (`keepLost`) writes the lost workers alone, which `Ok` does not read. -/
theorem ok_keepLost {x : Stepping} {l : Option LostWorker} (h : Ok s e A x) : Ok s e A (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact ⟨h.issue, h.owner, h.applied, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

/-- A settle's run-end pass: each run it finds over ends, with the tasks still owed for it withdrawn as run
end. -/
theorem Ok.endOverRuns {st : Stepping} {starting : Option StartPlace} (h : Ok s e A st)
    (he : e.kind = EventSettle ∨ e.kind = EventSettleStart) : Ok s e A (endOverRuns st starting) := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, Ok s e A b0.1 →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, Ok s e A b.1 → Ok s e A (Id.run (f r b)).value.1) →
      Ok s e A (Id.run (forIn l b0 f)).1 :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => Ok s e A b.1) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine ok_setOpenRuns (hloop _ _ _ h fun r _ b hb => ?_)
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact ok_endRun (r := r) hb he (by rename_i hc; simp only [Bool.and_eq_true, decide_eq_true_eq] at hc; exact hc.1)
    · exact ok_emit' (f := runEnd r) hb (by rfl)
  · refine hloop _ _ _ h fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact ok_endRun (r := r) hb he (by rename_i hc; simp only [Bool.and_eq_true, decide_eq_true_eq] at hc; exact hc.1)
    · exact ok_emit' (f := runEnd r) hb (by rfl)

theorem endOverRuns_tasks (st : Stepping) (starting : Option StartPlace) :
    (endOverRuns st starting).s.tasks = st.s.tasks := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, b0.1.s.tasks = st.s.tasks →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, b.1.s.tasks = st.s.tasks →
        (Id.run (f r b)).value.1.s.tasks = st.s.tasks) →
      (Id.run (forIn l b0 f)).1.s.tasks = st.s.tasks :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => b.1.s.tasks = st.s.tasks) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine hloop _ _ _ rfl fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact (C5Reach.emit_tasks _ _).trans ((SettleFrame.mootOwed_tasks _ _ _).trans hb)
    · exact (C5Reach.emit_tasks _ _).trans hb
  · refine hloop _ _ _ rfl fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact (C5Reach.emit_tasks _ _).trans ((SettleFrame.mootOwed_tasks _ _ _).trans hb)
    · exact (C5Reach.emit_tasks _ _).trans hb

/-- A `SettleStart`'s effects: its run-end pass from the input state. -/
theorem good_settleStart {t : Core.Time} {p : StartPlace} (he : e.kind = EventSettleStart) :
    Good s e (settleStart s t p).2 :=
  (Ok.endOverRuns (ok_initAt t (by rw [he]; decide)) (Or.inr he)).good

/-- A loop with an early return whose every pass returns nothing or `v` returns nothing or `v`. -/
theorem forIn_none_or {α β γ : Type} (l : List α) (b0 : β) (v : γ)
    (f : α → Option γ × β → Id (ForInStep (Option γ × β)))
    (hf : ∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some v) :
    (Id.run (forIn l ((none : Option γ), b0) f)).1 = none ∨ (Id.run (forIn l ((none : Option γ), b0) f)).1 = some v :=
  forIn_inv (fun b : Option γ × β => b.1 = none ∨ b.1 = some v) (Or.inl rfl) fun a _ b _ => hf a b

/-- An `AwaitAgent`'s effects: nothing where the start it hands over is not its task's step there or a valid held
start of it stands; else the tasks owed there withdrawn and the start held, with its `Open` (`ok_moot_waitAgent`),
entered by the event (`C5Frames.AwaitEntry`). -/
theorem good_awaitAgent {t : Core.Time} (he : e.kind = EventAwaitAgent) :
    Good s e (awaitAgent s t e.agentStart).2 := by
  have hpr : e.kind ≠ EventPullRequest := by rw [he]; decide
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks e.agentStart.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · exact good_nil
  rename_i hok
  have hok' : ok = true := by simpa using hok
  rw [hok'] at hti
  obtain ⟨-, hmem, hid⟩ := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hti])
  rw [hti] at hmem hid
  generalize hst : stepAt (s.tasks.getD ti default) e.agentStart.place = q
  obtain ⟨step, ok2⟩ := q
  dsimp only
  split
  · exact good_nil
  rename_i hg
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, hrole⟩, hph⟩, hcl⟩ := hg
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), t) f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters t (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
  split
  · rename_i r hr
    have hrs := key _ r (fun w b => by
      dsimp only [Id.run, pure, bind]
      repeat' split
      all_goals dsimp only [ForInStep.value]
      all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
    subst hrs
    exact good_nil
  split
  · -- The agent is free: the start is owed at once, or nothing where the core owes it already.
    split
    · exact good_nil
    · refine (Ok.enterReady (ok_initAt t hpr) (C5Frames.linked_getD (C5Frames.lines_refl s) ti) ?_ ?_).good
      · rw [hat, hst]
      · intro _
        exact Or.inr (Or.inr (Or.inr (Or.inl ⟨he, hid, hat, _, hmem, rfl, rfl, hrun,
          by rw [hat, hst]; simpa using hok2, by rw [hat, hst]; exact hrole, by rw [hat, hst]; exact hph,
          by rw [hat]; exact hcl⟩)))
  · refine (ok_moot_waitAgent (ok_initAt t hpr) (C5Frames.linked_getD (C5Frames.lines_refl s) ti)
      (fun o hmo => by simp only [Bool.and_eq_true, beq_iff_eq] at hmo; exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩)
      ?_ ?_ (keeps_forgetRunningAgent _ _)).good
    · intro _
      exact Or.inr (Or.inr (Or.inr (Or.inl ⟨he, hid, hat, _, hmem, rfl, rfl, hrun,
        by rw [hat, hst]; simpa using hok2, by rw [hat, hst]; exact hrole, by rw [hat, hst]; exact hph,
        by rw [hat]; exact hcl⟩)))
    · have h := C5Frames.role_named (C5Frames.linked_getD (C5Frames.lines_refl s) ti) (s.tasks.getD ti default).«at»
      simp only [hat, hst] at h
      rw [hat]
      exact h

/-- A loop with an early return of `v`, whose every pass from a state of nothing hands on nothing or returns `v`,
returns `v` where one of its elements `a0` always returns it. -/
theorem forIn_some {α β γ : Type} (v : γ) (f : α → Option γ × β → Id (ForInStep (Option γ × β))) (a0 : α)
    (hf : ∀ a b, (∃ b', f a (none, b) = ForInStep.yield (none, b')) ∨ (∃ b', f a (none, b) = ForInStep.done (some v, b')))
    (hfire : ∀ b, ∃ b', f a0 (none, b) = ForInStep.done (some v, b')) :
    ∀ (l : List α) (b0 : β), a0 ∈ l → (Id.run (forIn l ((none : Option γ), b0) f)).1 = some v
  | [], _, ha => absurd ha List.not_mem_nil
  | a :: l, b0, ha => by
    rw [List.forIn_cons]
    rcases List.mem_cons.mp ha with rfl | ha
    · obtain ⟨b', hb'⟩ := hfire b0
      rw [hb']
      rfl
    · rcases hf a b0 with ⟨b', hb'⟩ | ⟨b', hb'⟩
      · rw [hb']
        exact forIn_some v f a0 hf hfire l b' ha
      · rw [hb']
        rfl

/-- The effects a busy agent's wait appends: the task's earlier held starts' moots, its `await_agent` and one `Open`,
of a start, for the issue's architect, with the start bound. -/
theorem waitAgent_opens (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ l, (waitAgent q t step start since).effects = q.effects ++ l ∧
      (l.filter (·.kind == EffectOpen)).length = 1 ∧
      ∀ f ∈ l, f.kind = EffectOpen →
        f.open.kind = "start" ∧ f.open.owner = q.s.owner ∧ f.open.workLimit = Core.StartBound := by
  have hsm := startMoots_mootAgentTask q t.id Core.EntrySuperseded
  generalize hmid : mootAgentTask q t.id Core.EntrySuperseded = mid at hsm
  obtain ⟨l, hl, hlk⟩ := hsm.effects
  have hl0 : l.filter (·.kind == EffectOpen) = [] := by
    rw [List.filter_eq_nil_iff]
    intro f hf
    rw [(hlk f hf).1]
    decide
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  refine ⟨?l, ?eff, ?one, ?op⟩
  case eff =>
    rw [hl, List.append_assoc, List.append_assoc]
  case one =>
    simp [List.filter_append, EffectAwaitAgent, EffectOpen]
    intro a ha
    rw [(hlk a ha).1]
    decide
  case op =>
    intro f hf hk
    rcases List.mem_append.mp hf with hf | hf
    · exact absurd ((hlk f hf).1.symm.trans hk) (by decide)
    · simp only [List.mem_append, List.mem_singleton] at hf
      rcases hf with rfl | rfl
      · exact absurd hk (by simp [EffectAwaitAgent, EffectOpen])
      · exact ⟨rfl, hsm.owner, rfl⟩

/-- The `Open`s of an `AwaitAgent`'s hand-off of a start: one, a start's, for the issue's architect, with the start
bound. -/
theorem awaitAgent_main_opens (s : State) (at_ : Core.Time) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (m : Owed → Bool) :
    ((waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t step
        start since).effects.filter (·.kind == EffectOpen)).length ≤ 1 ∧
      ∀ f ∈ (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t
        step start since).effects, f.kind = EffectOpen →
        f.open.kind = "start" ∧ f.open.owner = s.owner ∧ f.open.workLimit = Core.StartBound := by
  obtain ⟨l, hl, hone, hopen⟩ := waitAgent_opens
    (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t step start since
  have hq := keeps_forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id
  rw [hq.owner, mootOwed_eq] at hopen
  dsimp only at hopen
  rw [hl, hq.effects, mootOwed_eq]
  dsimp only
  have hmoots : ∀ f ∈ emitted (mootOf s.issue Core.EntrySuperseded) s.lastEffect (s.owed.filter m),
      f.kind = EffectMoot := fun f hf => (mem_emitted_moot hf).1
  have h0 : (emitted (mootOf s.issue Core.EntrySuperseded) s.lastEffect (s.owed.filter m)).filter
      (·.kind == EffectOpen) = [] := by
    rw [List.filter_eq_nil_iff]
    intro f hf
    rw [hmoots f hf]
    decide
  refine ⟨?_, fun f hf hk => ?_⟩
  · rw [List.nil_append, List.filter_append, List.length_append, hone, h0]
    simp
  · rw [List.nil_append] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact absurd ((hmoots f hf).symm.trans hk) (by decide)
    · exact hopen f hf hk

/-- A `Settle`'s release of the tasks held for their children: each is held again by a hold that still holds it, or
runs again and is entered where it stands, an entry of the event (`C5Frames.ReleaseEntry`). -/
theorem Ok.releaseHeldRetro {st : Stepping} (h : Ok s e A st) (he : e.kind = EventSettle)
    (hids : C5Frames.DistinctTasks s → st.s.tasks.map (·.id) = s.tasks.map (·.id)) :
    Ok s e A (releaseHeldRetro st) := by
  let P : Stepping → Prop := fun b => Ok s e A b ∧ (C5Frames.DistinctTasks s → b.s.tasks.map (·.id) = s.tasks.map (·.id))
  unfold Workflow.releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine (forIn_range_inv P ⟨h, hids⟩ fun ti b hb => ?_).1
  obtain ⟨hb, hbi⟩ := hb
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨hb, hbi⟩
  rename_i hguard
  split
  · exact ⟨hb, hbi⟩
  rename_i hheld
  generalize retroHoldOf b.s (b.s.tasks.getD ti default) = q
  obtain ⟨hold, holds⟩ := q
  dsimp only
  have hlink := C5Frames.linked_getD hb.lines ti
  have hstep : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hguard
    simpa using hguard.1
  split
  · exact ⟨Ok.holdRetro hb hlink, fun hd =>
      ((SettleFrame.frame_holdRetro b ti _ hold default rfl).1.2.2.1).trans (hbi hd)⟩
  · have hlt : ti < b.s.tasks.length := by
      by_cases hn : ti < b.s.tasks.length
      · exact hn
      · have hd0 : b.s.tasks.getD ti default = default := by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none]
        rw [hd0, stepAt_nil rfl] at hstep
        exact absurd hstep (by decide)
    -- The released task: `b`'s at `ti`, running again; its id and line are the input's (`hlink`).
    have hentry : MergeEntered s e (b.s.tasks.getD ti default).id (b.s.tasks.getD ti default).«at» := by
      intro _
      refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inr (Or.inl ?_)⟩))))
      rcases hlink with ⟨hl, -⟩ | ⟨original, ho, hi, hline, -, -, -⟩
      · rw [stepAt_nil hl] at hstep
        exact absurd hstep (by decide)
      refine ⟨original, ho, hi, ?_⟩
      have hs : stepAt original (b.s.tasks.getD ti default).«at» =
          stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at» := by
        simp only [stepAt, hline]
      rw [hs, hline]
      have hh : (heldBefore (b.s.tasks.getD ti default)).2 = true := by simpa using hheld
      unfold heldBefore at hh
      dsimp only at hh
      split at hh
      · rename_i hr
        exact Or.inl (beq_iff_eq.mp hr)
      · split at hh
        · rename_i _ hm
          simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hm
          exact Or.inr hm
        · exact absurd hh (by decide)
    have hids2 :
        (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }).map
          (·.id) = b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    have hlt' :
        ti < (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget :
        (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }).getD
          ti default = { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false } :=
      C5Frames.getD_set_self hlt
    have hidx : C5Frames.DistinctTasks s →
        taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false })
          (b.s.tasks.getD ti default).id = (ti, true) := fun hd => by
      have h1 := C5Frames.taskIndex_nodup (by rw [hids2, hbi hd]; exact hd) hlt'
      rw [hget] at h1
      exact h1
    refine ⟨Ok.enter (ok_update hb (C5Frames.lines_putTask hb.lines (C5Frames.linked_of_fields hlink rfl rfl)))
      (C5Frames.linked_of_fields hlink rfl rfl) hentry (fun hd => ⟨ti, hidx hd, hget⟩) (Or.inr (Or.inr (Or.inl he))),
        fun hd => ?_⟩
    have hf : (taskIndex
        (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false })
        (b.s.tasks.getD ti default).id).2 = true := by rw [hidx hd]
    refine ((SettleFrame.frame_enter _ _ _ _ _ _ hf (by rw [hids2, hbi hd]; exact hd)).1.2.2.1).trans ?_
    exact hids2.trans (hbi hd)

/-- A `Settle`'s joins made again: each a quiet `join`, its task's join no longer unqueued. -/
theorem Ok.joinCarried {st : Stepping} (h : Ok s e A st) : Ok s e A (joinCarried st) := by
  unfold Workflow.joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine forIn_range_inv (Ok s e A) h fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  generalize stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at» = q
  obtain ⟨step, ok⟩ := q
  dsimp only
  split
  · exact hb
  · exact ok_emit' (ok_update hb (C5Frames.lines_putTask hb.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines ti) rfl rfl))) (by rfl)

/-- The end of the waits for a verifying, where no task verifies: each writes one task's wait, and no obligation opens,
closes or is withdrawn. -/
theorem Ok.releaseVerifying {st : Stepping} (h : Ok s e A st) : Ok s e A (releaseVerifying st) := by
  unfold Workflow.releaseVerifying
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine forIn_range_inv (Ok s e A) h fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  split
  · exact hb
  · exact ok_update hb (C5Frames.lines_putTask hb.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines ti) rfl rfl))

/-- The stepping a `Settle` hands its attestation pass (`releaseVerifying` of the input, LEGION's ruling (a)) meets
that pass's contract: each task it moves on ran and waited for its attestation, or for a verifying the release ended,
in the input. -/
theorem settleOK_released {t : Core.Time} (he : e.kind = EventSettle) :
    SettleOK s e (releaseVerifying { s, effects := [], «at» := t }) := by
  intro hd
  rw [releaseVerifying_eq]
  split
  · exact ⟨hd, fun ha hl T hT hs hw =>
      Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inl ⟨ha, hl, T, hT, rfl, hs, Or.inl hw, rfl⟩⟩))))⟩
  · refine ⟨?_, fun ha hl T hT hs hw => ?_⟩
    · show ((s.tasks.map releasedTask).map (·.id)).Nodup
      have hm : (s.tasks.map releasedTask).map (·.id) = s.tasks.map (·.id) := by
        rw [List.map_map]
        congr 1
        funext x
        obtain ⟨w, hw⟩ := releasedTask_eq x
        show (releasedTask x).id = x.id
        rw [hw]
      rw [hm]
      exact hd
    · obtain ⟨T0, hT0, rfl⟩ := List.mem_map.mp hT
      obtain ⟨w, hw0⟩ := releasedTask_eq T0
      have hs0 : T0.state = TaskRunning := by rw [hw0] at hs; exact hs
      refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inl ⟨ha, hl, T0, hT0, by rw [hw0], hs0, ?_, by rw [hw0]⟩⟩))))
      by_cases hv : (T0.wait != WaitVerifying) = true
      · have hr : releasedTask T0 = T0 := by simp only [releasedTask, hv, ↓reduceIte]
        rw [hr] at hw
        exact Or.inl hw
      · right
        simpa using hv

/-- A `Settle` settles sign-offs and attestation waits, ends runs, releases held retro work, joins carried waits,
starts carried reruns, and returns work whose own head's read lacks an input. -/
theorem good_settle {t : Core.Time} (he : e.kind = EventSettle) : Good s e (settle s t).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t (by rw [he]; decide)
  have hR := Ok.releaseVerifying h0
  have hset : SettleOK s e (releaseVerifying { s, effects := [], «at» := t }) := settleOK_released he
  have hW0 : C5Frames.DistinctTasks s → WaitsEntered s e (releaseVerifying { s, effects := [], «at» := t }) :=
    fun hd ha hl i hi hr hw =>
      (hset hd).2 (hR.settings.1.trans ha) (hR.settings.2.trans hl) _ (WaitsFrame.getD_mem hi) hr hw
  have h1 := Ok.settleAttestations hR hset (Or.inr (Or.inl he)) fun hd => ⟨releaseVerifying_ids _, hW0 hd⟩
  have h2 := Ok.endOverRuns (starting := none) h1.1 (Or.inl he)
  have h3 := Ok.releaseHeldRetro h2 he fun hd => by
    rw [endOverRuns_tasks]
    exact (h1.2 hd).1
  exact (Ok.returnLacking (Rows.oweCarriedReruns_induct _ (Ok.joinCarried h3)
    (fun _ _ _ hx => Ok.oweRerun hx (Or.inr (Or.inr (Or.inl he))))) he).good

/-- The sign-off event's effects: a refusal emits only its refusal; otherwise the attestation settle runs on the state
with the acceptance's row written, so each move is a sign-off's entry of the event (`C5Frames.SignOffEntry`) or the
attestation pass's move of a task waiting for its attestation, and each rejoin the attestation pass's, as at a
`Settle`. -/
theorem good_signOff {t : Core.Time} {task : String} (he : e.kind = EventSignOff) : Good s e (signOff s t task).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t (by rw [he]; decide)
  unfold Workflow.signOff
  generalize signOffJudged s task = j
  obtain ⟨code, words, ti⟩ := j
  dsimp only
  split
  · exact good_refuse h0
  · have hr : Ok s e s.applied
        { s := { s with rows := putRow s.rows (signedOffRow s (s.tasks.getD ti default) t) }, effects := [], «at» := t } :=
      ok_update h0 (C5Frames.lines_refl s)
    have hW0 : WaitsEntered s e
        { s := { s with rows := putRow s.rows (signedOffRow s (s.tasks.getD ti default) t) }, effects := [], «at» := t } :=
      fun ha hl i hi hr hw =>
        Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inl ⟨ha, hl, _, WaitsFrame.getD_mem hi, rfl, hr,
          Or.inl hw, rfl⟩⟩)))))
    have hset : SettleOK s e
        { s := { s with rows := putRow s.rows (signedOffRow s (s.tasks.getD ti default) t) }, effects := [], «at» := t } :=
      fun hd => ⟨hd, fun ha hl T hT hs hw =>
        Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inl ⟨ha, hl, T, hT, rfl, hs, Or.inl hw, rfl⟩⟩)))))⟩
    exact (Ok.settleAttestations hr hset (Or.inr (Or.inr he)) (fun _ => ⟨rfl, hW0⟩)).1.good

/-! ### A run's end, on the pass -/

/-- An effect of the run-end pass: a step moot by run end, or a `stopped` `end_step`. -/
def RunEndEffect (f : Effect) : Prop :=
  f.kind = EffectMoot ∧ f.moot.kind = ObligationStep ∧ f.moot.by_ = Core.RunEnd ∨
    f.kind = EffectEndStep ∧ f.step.result = ResultStopped

/-- `o` is owed for the run the `end_step` `g` names: its task, role and entry. -/
def OwedForRun (o : Owed) (g : Effect) : Prop :=
  o.task = g.step.task ∧ o.role = g.step.role ∧ o.entry = g.step.entry

/-- The `end_step` `g` names the run a start at `q` runs again at its own entry: of `q`'s task, place, role and entry,
that entry not 0. This is the decided case alone: the engine's `startAgainAt`, a relaunch on another role profile,
which LEGION accepted at 2026-12-17T02:45Z (INFRA-3570 S2). The task owed for that run is the new run's, so the run
end keeps it. -/
def RerunAt (q : StartPlace) (g : Effect) : Prop :=
  q.entry ≠ 0 ∧ g.step.task = q.task ∧ g.step.place = q.place ∧ g.step.role = q.role ∧ g.step.entry = q.entry

instance (q : StartPlace) (g : Effect) : Decidable (RerunAt q g) := by unfold RerunAt; infer_instance

/-- `RerunAt` of the start of a settle before a start; nothing for a `Settle` (`none`). -/
def Rerun (p : Option StartPlace) (g : Effect) : Prop := ∃ q, p = some q ∧ RerunAt q g

/-- What the run-end pass of a start at `p` (`none` for a `Settle`) has done so far from `st0`: appended only run-end
effects `m`, owed nothing new, and left no owed task of a run whose `end_step` (entry above 0) it emitted, but for the
run the start runs again at its own entry (`Rerun`). -/
def RunEndSoFar (p : Option StartPlace) (st0 b : Stepping) : Prop :=
  ∃ m, b.effects = st0.effects ++ m ∧ (∀ f ∈ m, RunEndEffect f) ∧ (∀ o ∈ b.s.owed, o ∈ st0.s.owed) ∧
    ∀ g ∈ m, g.kind = EffectEndStep → 0 < g.step.entry → ¬ Rerun p g → ∀ o ∈ b.s.owed, ¬ OwedForRun o g

theorem RunEndSoFar.refl (p : Option StartPlace) (st0 : Stepping) : RunEndSoFar p st0 st0 :=
  ⟨[], by simp, by simp, fun _ h => h, by simp⟩

theorem RunEndSoFar.endRun {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b) :
    RunEndSoFar p st0 (emit (mootOwed b (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry)
      Core.RunEnd) (runEnd r)).2 := by
  obtain ⟨m, he, hm, ho, hc⟩ := h
  refine ⟨m ++ (emitted (mootOf b.s.issue Core.RunEnd) b.s.lastEffect
      (b.s.owed.filter fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) ++
      [{ runEnd r with id := (mootOwed b (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry)
        Core.RunEnd).s.lastEffect + 1 }]), ?_, ?_, ?_, ?_⟩
  · rw [emit_eq]
    dsimp only
    rw [mootOwed_eq]
    dsimp only
    rw [he, List.append_assoc, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact hm f hf
    rcases List.mem_append.mp hf with hf | hf
    · obtain ⟨hk, hby⟩ := mem_emitted_moot hf
      obtain ⟨o, -, hfo⟩ := mem_emitted hf
      exact Or.inl ⟨hk, by rw [hfo]; rfl, hby⟩
    · simp only [List.mem_singleton] at hf
      subst hf
      exact Or.inr ⟨rfl, rfl⟩
  · intro o hoo
    simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
    exact ho o hoo.1
  · intro g hg hk hpos hnr o hoo
    simp only [emit_eq, mootOwed_eq, List.mem_filter] at hoo
    rcases List.mem_append.mp hg with hg | hg
    · exact hc g hg hk hpos hnr o hoo.1
    rcases List.mem_append.mp hg with hg | hg
    · exact absurd ((mem_emitted_moot hg).1.symm.trans hk) (by decide)
    · simp only [List.mem_singleton] at hg
      subst hg
      rintro ⟨h1, h2, h3⟩
      simp [runEnd, h1, h2, h3] at hoo

theorem RunEndSoFar.endRunNoEntry {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b)
    (hr : ¬ r.entry > 0) : RunEndSoFar p st0 (emit b (runEnd r)).2 := by
  obtain ⟨m, he, hm, ho, hc⟩ := h
  refine ⟨m ++ [{ runEnd r with id := b.s.lastEffect + 1 }], ?_, ?_, ho, ?_⟩
  · rw [emit_eq]
    dsimp only
    rw [he, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact hm f hf
    · simp only [List.mem_singleton] at hf
      subst hf
      exact Or.inr ⟨rfl, rfl⟩
  · intro g hg hk hpos hnr o hoo
    rcases List.mem_append.mp hg with hg | hg
    · exact hc g hg hk hpos hnr o hoo
    · simp only [List.mem_singleton] at hg
      subst hg
      exact absurd hpos hr

/-- The end of the run a start at `p` runs again at its own entry: its `end_step` alone, every owed task kept. -/
theorem RunEndSoFar.restart {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b)
    (hr : restartsEntry p r = true) : RunEndSoFar p st0 (emit b (runEnd r)).2 := by
  obtain ⟨m, he, hm, ho, hc⟩ := h
  refine ⟨m ++ [{ runEnd r with id := b.s.lastEffect + 1 }], ?_, ?_, ho, ?_⟩
  · rw [emit_eq]
    dsimp only
    rw [he, List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with hf | hf
    · exact hm f hf
    · simp only [List.mem_singleton] at hf
      subst hf
      exact Or.inr ⟨rfl, rfl⟩
  · intro g hg hk hpos hnr o hoo
    rcases List.mem_append.mp hg with hg | hg
    · exact hc g hg hk hpos hnr o hoo
    · simp only [List.mem_singleton] at hg
      subst hg
      cases p with
      | none => simp [restartsEntry] at hr
      | some q =>
        simp only [restartsEntry, Option.any_some, Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hr
        obtain ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h5⟩ := hr
        exact absurd ⟨q, rfl, h1, h2, h3, h4, h5⟩ hnr

/-- C5 at a run's end, on the pass (`doc.go`, "A Settle at time t", its second pass, and "A SettleStart at time
t"): the run-end pass appends only step moots by run end and `stopped` `end_step`s, owes nothing new, and after it no
owed task is owed for a run it ended (its task, role and an entry above 0), but for the run a start runs again at its
own entry, whose owed task the new run carries (`Rerun`). By the input rule, that task, role and entry name the run
alone (`C5Frames.RunEntryNamesRun`). -/
theorem endOverRuns_pass (st : Stepping) (p : Option StartPlace) : RunEndSoFar p st (endOverRuns st p) := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, RunEndSoFar p st b0.1 →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, RunEndSoFar p st b.1 → RunEndSoFar p st (Id.run (f r b)).value.1) →
      RunEndSoFar p st (Id.run (forIn l b0 f)).1 :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => RunEndSoFar p st b.1) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine hloop _ _ _ (RunEndSoFar.refl p st) fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact hb.endRun (r := r)
    · rename_i hc
      by_cases hp : r.entry > 0
      · exact hb.restart (by simpa [hp] using hc)
      · exact hb.endRunNoEntry (r := r) hp
  · refine hloop _ _ _ (RunEndSoFar.refl p st) fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact hb.endRun (r := r)
    · rename_i hc
      by_cases hp : r.entry > 0
      · exact hb.restart (by simpa [hp] using hc)
      · exact hb.endRunNoEntry (r := r) hp

/-- Go's `Step` at a `pull_request` event: the implementing gate's own event, or the widened one (S3). -/
theorem good_pullRequestStep {t : Core.Time} (he : e.kind = EventPullRequest) :
    Good s e (pullRequestStep s t e.pullRequest).2 := by
  unfold pullRequestStep
  split
  · rename_i hc
    have hc' : e.pullRequest.cause = "" := by simpa using hc
    exact good_pullRequestEvent he (by rw [hc']; decide)
  · rename_i hc
    exact good_roundEvent he (by simpa using hc)

/-! ## The S6 requests: the move back, the retry and the lost worker -/

/-- The task at `ti` of `st` moves back, by the event, to `target`: an entry of the event at the first index of its
id. -/
def MovesBack (s : State) (e : Event) (st : Stepping) (ti : Nat) (target : Int64) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id target

theorem Ok.moveBack {st : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice} {w : StepRecord}
    (h : Ok s e A st) (hmb : MovesBack s e st ti target) (hre : RerunEvent s e) :
    Ok s e A (moveBack st ti target reason n w) := by
  ok_unfold [Workflow.moveBack]
  repeat' ok_step2
  all_goals first
    | exact h.lines
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines _) rfl rfl
    | (unfold MergeEntered
       intro hd
       exact (hmb hd).2)
    | (unfold StandsIn
       intro hd
       exact ⟨ti, stands_put' (hmb hd).1 rfl⟩)

theorem getD_mem_of_lt {l : List Task} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some]
  exact List.getElem_mem h

/-- A move back's effects: its refusal, or its carry, the move's entry of the task at the earlier place, the end of
the run it left, and its post. -/
theorem good_backward {t : Core.Time} (he : e.kind = EventBackward) : Good s e (backward s t e.backward).2 := by
  have hpr : e.kind ≠ EventPullRequest := by rw [he]; decide
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t hpr
  unfold backward
  split
  · exact good_refuse h0
  · rename_i ti target hj
    have hm := S6Judge.backwardJudge_applied hj
    have hmv : Ok s e s.applied { ({ s, effects := [], «at» := t } : Stepping) with s.movedAt := t } :=
      ⟨h0.issue, h0.owner, h0.applied, h0.good, h0.owed, h0.lines, h0.pull, h0.waiters, h0.generation, h0.settings⟩
    have hent : ∀ X : Stepping, X.s.tasks = s.tasks → MovesBack s e X ti target := by
      intro X hX hd
      rw [hX]
      exact ⟨SettleFrame.taskIndex_nodup hd hm.index,
        Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
          ⟨he, _, getD_mem_of_lt hm.index, rfl, hm.pos, hm.earlier⟩))))))⟩
    unfold applyBackward
    dsimp only
    have hre : RerunEvent s e := Or.inr (Or.inr (Or.inr (Or.inr (Or.inl he))))
    refine (ok_ite (A := s.applied) (Ok.moveBack ?_ ?_ hre) (ok_emit' (Ok.moveBack ?_ ?_ hre) rfl)).good
    all_goals first
      | (split
         · exact ok_emit' hmv rfl
         · exact hmv)
      | (split
         · exact hent _ (by rw [emit_eq])
         · exact hent _ rfl)

/-- A retry's effects: its refusal, nothing, the start held again as a hand-off of a busy agent's start holds it, the
step's current entry owed or re-sent, or the step entered as a move enters it. -/
theorem good_retry {t : Core.Time} (he : e.kind = EventRetry) : Good s e (retry s t e.retry).2 := by
  have hpr : e.kind ≠ EventPullRequest := by rw [he]; decide
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t hpr
  unfold retry
  generalize hj : retryJudge s t e.retry = j
  cases j with
  | refused status code words => exact good_refuse h0
  | nothing => exact good_nil
  | rehold ti start since =>
    have hr := S6Judge.retryJudge_rehold hj
    unfold restartOut
    dsimp only
    refine (ok_moot_waitAgent h0 (C5Frames.linked_getD (C5Frames.lines_refl s) ti)
      (fun o hmo => by simp only [Bool.and_eq_true, beq_iff_eq] at hmo; exact ⟨hmo.1.1, hmo.1.2, hmo.2⟩)
      ?_ ?_ (keeps_forgetRunningAgent _ _)).good
    · intro _
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
        ⟨he, _, getD_mem_of_lt hr.index, rfl, rfl, hr.running, Or.inl hr.waits⟩))))))
    · exact C5Frames.role_named (C5Frames.linked_getD (C5Frames.lines_refl s) ti) _
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact (ok_owe (ok_keepLost h0) (Or.inr rfl) (S6Judge.retryJudge_owes (Or.inl hj)).2.1).good
  | resend o => exact (ok_resend h0 rfl).good
  | enter ti fresh reason =>
    have hr := S6Judge.retryJudge_enter hj
    rw [S6Judge.restartOut_enter_eq]
    refine (Ok.enter h0 (C5Frames.linked_getD (C5Frames.lines_refl s) ti) ?_ ?_
      (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr he)))))).good
    · intro hd
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
        ⟨he, _, getD_mem_of_lt hr.index, rfl, rfl, hr.running, Or.inr (hr.wait hd)⟩))))))
    · intro hd
      exact ⟨ti, C5Frames.taskIndex_nodup hd hr.index, rfl⟩
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact (ok_emit' (ok_keepLost h0) rfl).good
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact (Ok.awaitChildren h0 (C5Frames.linked_getD (C5Frames.lines_refl s) ti)).good

/-- A lost worker's effects: nothing, the step's current entry owed with its open, or, at its bound, the notice that
its restarts stopped. -/
theorem good_workerLost {t : Core.Time} (he : e.kind = EventWorkerLost) :
    Good s e (workerLost s t e.workerLost).2 := by
  have hpr : e.kind ≠ EventPullRequest := by rw [he]; decide
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t hpr
  unfold workerLost
  rcases S6Judge.workerLostJudge_shape s t e.workerLost with hj | ⟨o, p, hj⟩ | ⟨o, p, l, hj⟩ <;> rw [hj]
  · exact good_nil
  · rw [S6Judge.restartOut_reowe_eq]
    exact (ok_owe (ok_keepLost h0) (Or.inr rfl) (S6Judge.workerLostJudge_reowe hj).2.1).good
  · rw [S6Judge.restartOut_stopped_eq]
    exact (ok_emit' (ok_keepLost h0) rfl).good

/-- The effects of every step of the copy: each `Open` right after its trigger, each `Close` at its
outcome, each `Moot` at its withdrawal. -/
theorem step_good (s : State) (e : Event) : Good s e (step s e).2 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact report_good (beq_iff_eq.mp h1)
  · by_cases h2 : (e.kind == EventDelivered) = true
    · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte, closeOwed_eq, List.nil_append]
      refine ⟨?_, ?_, ?_⟩
      · exact paired_closes
      · intro f hf _
        obtain ⟨o, ho, hfo⟩ := mem_emitted hf
        obtain ⟨hol, hm⟩ := List.mem_filter.mp ho
        have hfc : f.close = (closeOf s.issue Core.Delivered o).close := by rw [hfo]
        exact Or.inl ⟨o, hol, by rw [hfc]; rfl, Or.inl ⟨by rw [hfc]; rfl, beq_iff_eq.mp h2, beq_iff_eq.mp hm⟩⟩
      · intro f hf hk
        exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
    · by_cases h3 : (e.kind == EventPullRequest) = true
      · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
        exact good_pullRequestStep (beq_iff_eq.mp h3)
      · have hp : e.kind ≠ EventPullRequest := fun h => h3 (beq_iff_eq.mpr h)
        by_cases h4 : (e.kind == EventAgentAvailable) = true
        · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
          exact good_agentAvailable hp (fun _ hg => ⟨beq_iff_eq.mp h4, hg⟩)
            fun hg _ _ _ _ => Or.inl ⟨beq_iff_eq.mp h4, hg⟩
        by_cases h7 : (e.kind == EventAwaitAgent) = true
        · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
          exact good_awaitAgent (beq_iff_eq.mp h7)
        by_cases h8 : (e.kind == EventSettle) = true
        · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
          exact good_settle (beq_iff_eq.mp h8)
        by_cases h9 : (e.kind == EventSettleStart) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
          exact good_settleStart (beq_iff_eq.mp h9)
        by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
          simp only [Bool.and_eq_true, beq_iff_eq] at h6
          refine good_agentAvailable hp (fun hn => absurd hn (by simp)) fun _ _ _ _ hpt => ?_
          simp only [Option.any_some, Bool.or_eq_false_iff, bne_eq_false_iff_eq] at hpt
          exact Or.inr ⟨h6.1, h6.2, hpt.1, hpt.2⟩
        by_cases h10 : (e.kind == EventSignOff) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
          exact good_signOff (beq_iff_eq.mp h10)
        by_cases h11 : (e.kind == EventBackward) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
          exact good_backward (beq_iff_eq.mp h11)
        by_cases h12 : (e.kind == EventRetry) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
          exact good_retry (beq_iff_eq.mp h12)
        by_cases h13 : (e.kind == EventWorkerLost) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
          exact good_workerLost (beq_iff_eq.mp h13)
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
          exact good_nil

/-! ## Keys -/

theorem appliedOf_cons (a : Applied) (l : List Applied) (k : String) :
    appliedOf (a :: l) k = if (a.key == k) = true then (a, true) else appliedOf l k := by
  unfold appliedOf
  simp only [List.forIn_cons]
  split <;> rfl

theorem appliedOf_absent : ∀ {l : List Applied} {k : String}, (appliedOf l k).2 = false → ∀ a ∈ l, a.key ≠ k
  | [], _, _, a, ha, _ => by simp at ha
  | b :: l, k, h, a, ha, hk => by
    rw [appliedOf_cons] at h
    split at h
    · simp at h
    · rename_i hb
      rcases List.mem_cons.mp ha with rfl | ha
      · exact hb (beq_iff_eq.mpr hk)
      · exact appliedOf_absent h a ha hk

theorem appliedOf_append_absent : ∀ (l1 l2 : List Applied) (k : String), (∀ a ∈ l1, a.key ≠ k) →
    appliedOf (l1 ++ l2) k = appliedOf l2 k
  | [], _, _, _ => rfl
  | b :: l1, l2, k, h => by
    have hb : (b.key == k) = false := beq_eq_false_iff_ne.mpr (h b List.mem_cons_self)
    rw [List.cons_append, appliedOf_cons, hb]
    exact appliedOf_append_absent l1 l2 k fun a ha => h a (List.mem_cons_of_mem _ ha)

theorem appliedOf_putApplied {l : List Applied} {k b : String} (h : (appliedOf l k).2 = false) :
    appliedOf (putApplied l { key := k, report := b }) k = ({ key := k, report := b }, true) := by
  have habs := appliedOf_absent h
  have hf := binarySearchFunc_found (x := l) (v := ({ key := k, report := b } : Applied))
    (cmp := fun x y => compare x.key y.key)
  unfold putApplied put
  rcases hb : binarySearchFunc l ({ key := k, report := b } : Applied) (fun x y : Applied => compare x.key y.key) with
    ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    rw [appliedOf_append_absent _ _ _ fun a ha => habs a (List.mem_of_mem_take ha), appliedOf_cons]
    simp
  · exfalso
    obtain ⟨hi, heq⟩ := hf rfl
    have hkey := Std.LawfulEqOrd.eq_of_compare heq
    have hmem : l.getD i default ∈ l := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
      exact List.getElem_mem hi
    exact habs _ hmem hkey

theorem putApplied_ne {l : List Applied} {k b : String} (h : (appliedOf l k).2 = false) :
    putApplied l { key := k, report := b } ≠ l := by
  intro he
  have h1 := appliedOf_putApplied (b := b) h
  rw [he] at h1
  have h2 := congrArg Prod.snd h1
  simp only at h2
  exact Bool.false_ne_true (h.symm.trans h2)

/-! ## Owed tasks -/

theorem owes_eq_any (claim : String) (run : Run) : ∀ l : List Owed,
    owes l claim run = l.any (fun o => o.claim == claim && o.task == run.task && o.place == run.place &&
      o.entry == run.entry)
  | [] => rfl
  | o :: l => by
    unfold owes
    simp only [List.forIn_cons, List.any_cons]
    split
    · rename_i h
      simp only [h, Bool.true_or]
      rfl
    · rename_i h
      simp only [Bool.not_eq_true] at h
      simp only [h, Bool.false_or]
      exact owes_eq_any claim run l

/-! ## The statements -/

/-- C5 (a) over a step function. Its last clause: a report the step takes from a state whose `applied` lacks its key
spends the key, with its body; the runner's `Spent` reads that (`workflowcore.go:206-210`), so the same report again
is answered `Repeat` with no step (`corerun/apply.go:198-206`). The clause "an applied retry emits nothing" is gone
with rule 1, the rule that answered it: no step meets a key `applied` holds (`Workflow.report`'s docstring). -/
def OpenOnce (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event),
    let effs := (stepFn s e).2
    (∀ (i : Nat) (hi : i < effs.length) (o : Core.Open), expects s effs[i] = some o →
      ∃ g, effs[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o) ∧
    (∀ (i : Nat) (hi : i < effs.length), effs[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < effs.length) (o : Core.Open), j + 1 = i ∧ expects s effs[j] = some o ∧
        effs[i].open = o) ∧
    (e.kind = EventReport → Taken s e.report → (appliedOf s.applied e.report.key).2 = false →
      (appliedOf (stepFn s e).1.applied e.report.key).2 = true ∧
        (appliedOf (stepFn s e).1.applied e.report.key).1.report = e.report.body)

def ResendOpensNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), let effs := (stepFn s e).2
    ∀ (i : Nat) (hi : i < effs.length),
      (effs[i].kind = EffectOweTask ∨ effs[i].kind = EffectOweEntry) → effs[i].owe.resent = true →
      (hnext : i + 1 < effs.length) → effs[i + 1].kind ≠ EffectOpen

/-- C5 (b) over a step function. A start's `Close` names a start open in the input or held earlier in
the step. -/
def CloseOnlyAtOutcome (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectClose → CloseOK s e (stepFn s e).2 f

/-- The events at which a rule of the copy withdraws an obligation (doc.go, "Rules of Step"), the owner's sign-off
included (its move enters the next place, INFRA-6532 S4); a delivery and any other work point withdraw nothing. -/
def Withdrawing (e : Event) : Prop :=
  e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventAgentAvailable ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∨ e.kind = EventAwaitAgent ∨ e.kind = EventSettle ∨
    e.kind = EventSettleStart ∨ e.kind = EventSignOff ∨ e.kind = EventBackward ∨ e.kind = EventRetry

/--
C5 (c) over a step function. A `Moot` occurs only at a `Withdrawing` event, never at a delivery or the work point of
a delivery or notice.
-/
def MootOnlyAtWithdrawal (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot →
    Withdrawing e ∧ MootOK s e (stepFn s e).2 f

/--
C5 (d) over a step function. A work point of any kind but a held start's (a step's delivery) changes nothing
and emits nothing. The work point of a held start closes nothing but that start, `started`.
-/
def WorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint →
    (e.point.kind ≠ "start" → stepFn s e = (s, [])) ∧
    ∀ f ∈ (stepFn s e).2, f.kind = EffectClose →
      f.close.kind = "start" ∧ f.close.episode = e.point.episode ∧ f.close.subject = e.point.subject ∧
        f.close.outcome = Core.Started

/-- C5 (a) for a report the step refuses without spending its key: sent again, it opens nothing. The key is one
`applied` lacks before the step, as on every state the runner steps (`Workflow.report`'s docstring: the loader leaves
`applied` empty, and a spent key is answered `Repeat` before any step); the reports whose key `applied` held were rule
1's, which is gone. -/
def RefusedAgainOpensNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventReport → (appliedOf s.applied e.report.key).2 = false →
    (stepFn s e).1.applied = s.applied → ∀ f ∈ (stepFn (stepFn s e).1 e).2, f.kind ≠ EffectOpen

/-- C5 for a settle before a start (`doc.go`, "A SettleStart at time t"): it emits only the run-end pass's effects,
step moots by run end and `stopped` `end_step`s; it owes, opens and closes nothing. -/
def SettleStartOnlyEnds (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettleStart → ∀ f ∈ (stepFn s e).2, RunEndEffect f

/-- C5 at a run's end for a settle before a start: no task stays owed for a run it ended (`end_step`, entry above
0), by its task, role and entry, but for the run the start runs again at its own entry (`RerunAt`: the engine's
`startAgainAt`, a relaunch on another role profile, the rule LEGION accepted at 2026-12-17T02:45Z, INFRA-3570 S2),
whose owed task the new run carries. That case is pinned by `SettleStartKeepsRerunOwed` (`SettleRerun.lean`): the
owed task is kept and every other effect of the settle is today's. The two together say what a settle before a start
does in every case; the statement before this rule held the start's owed task withdrawn, the lost start. -/
def SettleStartLeavesNothingOwed (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventSettleStart →
    ∀ g ∈ (stepFn s e).2, g.kind = EffectEndStep → 0 < g.step.entry → ¬ RerunAt e.starting g →
      ∀ o ∈ (stepFn s e).1.owed, ¬ OwedForRun o g

/-- C5 at an `AwaitAgent` (`doc.go`, "await_agent": "the core opens a bounded start obligation"; S2's rule, where a
free agent's start is owed at once instead of waiting): it opens at most one obligation, for the issue's owner —
the start obligation of the wait it opens, with the start bound, or the step obligation of the start it owes, with
the deliver bound. -/
def AwaitAgentOpensOneStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ((stepFn s e).2.filter (·.kind == EffectOpen)).length ≤ 1 ∧
    ∀ f ∈ (stepFn s e).2, f.kind = EffectOpen →
      f.open.owner = s.owner ∧
        ((f.open.kind = "start" ∧ f.open.workLimit = Core.StartBound) ∨
          (f.open.kind = ObligationStep ∧ f.open.workLimit = Core.DeliverBound))

/-- C5 for a start found busy again (`doc.go`, "AwaitAgent at time t": "Where AgentWaiters holds a core-owned wait
(Episode above 0) of that task, place and Generation that is still valid, nothing changes: a start found busy again
opens no second wait, and its one start obligation stays open"): where such a held start stands, an `AwaitAgent`
changes nothing and emits nothing. -/
def AwaitAgentHeldChangesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    (∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ w.generation = s.generation ∧ w.task = e.agentStart.task ∧
      w.place = e.agentStart.place ∧ staleWait s w = "") → stepFn s e = (s, [])

/-! ## The proofs -/

theorem step_settleStart_eq {s : State} {e : Event} (he : e.kind = EventSettleStart) :
    step s e = settleStart s e.«at» e.starting := by
  simp [step, he, EventSettleStart, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable,
    EventAwaitAgent, EventSettle]

theorem step_awaitAgent_eq {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    step s e = awaitAgent s e.«at» e.agentStart := by
  simp [step, he, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent]

/-- The `Open`s an `AwaitAgent` emits: at most one. A free agent's start opens its step obligation through the
entry (`Rows.opens_enterReady`), a busy one the start obligation of its wait (`awaitAgent_main_opens`), and a
hand-off the guard refuses opens none. -/
theorem await_agent_opens_at_most_one {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    ((step s e).2.filter (·.kind == EffectOpen)).length ≤ 1 := by
  rw [step_awaitAgent_eq he]
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks e.agentStart.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · simp
  generalize stepAt (s.tasks.getD ti default) e.agentStart.place = q
  obtain ⟨step', ok2⟩ := q
  dsimp only
  split
  · simp
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), e.«at») f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters e.«at» (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
  split
  · rename_i r hr
    have hrs := key _ r (fun w b => by
      dsimp only [Id.run, pure, bind]
      repeat' split
      all_goals dsimp only [ForInStep.value]
      all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
    subst hrs
    simp
  split
  · split
    · simp
    · have h := Rows.opens_enterReady { s, effects := [], «at» := e.«at» } (s.tasks.getD ti default) step'
        e.agentStart.claim e.agentStart.movedBack e.agentStart.report e.agentStart.reason default true
        e.agentStart.failed e.agentStart.fresh
      simp only [Rows.opens, Rows.count] at h
      rw [← List.countP_eq_length_filter]
      simpa using h
  · exact (awaitAgent_main_opens s e.«at» _ step' e.agentStart _ _).1

/-- C5 for a start found busy again: nothing changes. -/
theorem await_agent_held_changes_nothing : AwaitAgentHeldChangesNothing step := by
  intro s e he ⟨w, hw, hep, hgen, htask, hplace, hst⟩
  rw [step_awaitAgent_eq he]
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks e.agentStart.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · rfl
  rename_i hok
  have hok' : ok = true := by simpa using hok
  rw [hok'] at hti
  obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found (show (taskIndex s.tasks e.agentStart.task).2 = true by rw [hti])
  rw [hti] at hid
  dsimp only at hid
  generalize stepAt (s.tasks.getD ti default) e.agentStart.place = q
  obtain ⟨step, ok2⟩ := q
  dsimp only
  split
  · rfl
  rename_i hg
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨-, hat⟩, -⟩, -⟩, -⟩, -⟩ := hg
  have hinv : invalidAgentWait s w = "" := by rw [← staleWait_eq]; exact hst
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))),
      (∀ a b, (∃ b', f a (none, b) = ForInStep.yield (none, b')) ∨
        (∃ b', f a (none, b) = ForInStep.done (some (s, []), b'))) →
      (∀ b, ∃ b', f w (none, b) = ForInStep.done (some (s, []), b')) →
      (forIn (m := Id) s.agentWaiters ((none : Option (State × List Effect)), e.«at») f).1 = some (s, []) :=
    fun f hf hfire => forIn_some (s, []) f w hf hfire s.agentWaiters e.«at» hw
  rw [key _ ?hf ?hfire]
  case hf =>
    intro a b
    dsimp only
    split
    · exact Or.inl ⟨_, rfl⟩
    split
    · exact Or.inr ⟨_, rfl⟩
    split
    · exact Or.inl ⟨_, rfl⟩
    · exact Or.inl ⟨_, rfl⟩
  case hfire =>
    intro b
    refine ⟨b, ?_⟩
    have h1 : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
        w.place != (s.tasks.getD ti default).«at») = false := by
      rw [hgen, htask, hplace, ← hid, ← hat]
      simp
    have h2 : (w.episode != 0 && invalidAgentWait s w == "") = true := by
      simp [hep, hinv]
    simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]

/-- C5 for a settle before a start: only run-end effects. -/
theorem settle_start_only_ends : SettleStartOnlyEnds step := by
  intro s e he f hf
  rw [step_settleStart_eq he] at hf
  obtain ⟨m, hm, hmr, -, -⟩ := endOverRuns_pass { s, effects := [], «at» := e.«at» } (some e.starting)
  simp only [settleStart] at hf
  rw [hm, List.nil_append] at hf
  exact hmr f hf

/-- C5 at a run's end for a settle before a start: nothing stays owed for a run it ended. -/
theorem settle_start_leaves_nothing_owed : SettleStartLeavesNothingOwed step := by
  intro s e he g hg hk hpos hnr o ho
  rw [step_settleStart_eq he] at hg ho
  obtain ⟨m, hm, -, -, hc⟩ := endOverRuns_pass { s, effects := [], «at» := e.«at» } (some e.starting)
  simp only [settleStart] at hg ho
  rw [hm, List.nil_append] at hg
  exact hc g hg hk hpos (fun ⟨q, hq, hr⟩ => hnr (Option.some.inj hq ▸ hr)) o ho

theorem step_report_eq {s : State} {e : Event} (he : e.kind = EventReport) : step s e = report s e.«at» e.report := by
  simp only [step, he, beq_self_eq_true, ↓reduceIte]

theorem taken_applied {s : State} {e : Event} (hT : Taken s e.report) (he : e.kind = EventReport) :
    (report s e.«at» e.report).1.applied = putApplied s.applied { key := e.report.key, report := e.report.body } := by
  obtain ⟨st, hout, hok⟩ := taken_ok hT he
  rw [hout]
  exact hok.applied

/--
C5 (a): each non-resent `owe_task` or `owe_entry` effect is followed at once by one `Open` of kind `step` of the
owed run's subject, episode the owe's id, owner the issue's architect, work limit `DeliverBound`; the
`stop` of a task stops is followed at once by one `Open` of kind `notice` of `<issue>/<task>`, episode
the stop's id, `NoticeBound`; every `Open` is so preceded; and a report the step takes spends its key with its body.
-/
theorem open_once : OpenOnce step := by
  intro s e
  have hg := step_good s e
  refine ⟨paired_next s _ hg.1, paired_prev s _ hg.1, fun hk hT hA => ?_⟩
  rw [step_report_eq hk]
  have ha := taken_applied hT hk
  have hap := appliedOf_putApplied (b := e.report.body) hA
  exact ⟨by rw [ha, hap], by rw [ha, hap]⟩

/-- C5 at an `AwaitAgent`: at most one `Open`, the wait's start obligation or the owed start's step obligation. -/
theorem await_agent_opens_one_start : AwaitAgentOpensOneStart step := by
  intro s e he
  refine ⟨await_agent_opens_at_most_one he, fun f hf hk => ?_⟩
  obtain ⟨i, hi, hie⟩ := List.getElem_of_mem hf
  obtain ⟨-, h2, -⟩ := open_once s e
  obtain ⟨j, hj, o, -, hexp, hfo⟩ := h2 i hi (by rw [hie]; exact hk)
  rw [hie] at hfo
  unfold expects at hexp
  split at hexp
  · obtain rfl := Option.some.inj hexp.symm
    exact ⟨by rw [hfo], Or.inr ⟨by rw [hfo], by rw [hfo]⟩⟩
  · split at hexp
    · obtain rfl := Option.some.inj hexp.symm
      exact ⟨by rw [hfo], Or.inl ⟨by rw [hfo], by rw [hfo]⟩⟩
    · exact absurd hexp (by simp)

theorem resend_opens_nothing : ResendOpensNothing step := by
  intro s e
  dsimp only
  intro i hi hk hr hnext
  apply paired_none_next (step_good s e).1 i hi ?_ hnext
  rcases hk with hk | hk <;>
    simp [expects, hr, hk, EffectOweTask, EffectOweEntry, EffectAwaitAgent]

/--
C5 (b): a `Close` is emitted only for an owed task in `s.owed`, with outcome `delivered` only on a
delivered event naming its effect, and `advanced` only on a taken report of that task's run.
-/
theorem close_only_at_outcome : CloseOnlyAtOutcome step := fun s e => (step_good s e).2.1

/-- The workflow core moots a step obligation, a held start, or since INFRA-6532 spec R7 (revised 2026-12-19) a round
obligation, never a notice. -/
theorem workflow_moot_kind (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) :
    f.moot.kind = ObligationStep ∨ f.moot.kind = "start" ∨ f.moot.kind = "round" :=
  ((step_good s e).2.2 f hf hk).kind

/-- A step obligation is mooted as entry superseded or run end, or, no longer wanted, only where the event moves the
owed task off its place (`LeaveCause`, LEGION's decision of 2026-12-19 04:37:14Z); a held start by a withdrawal word; a
round obligation as no longer wanted. -/
theorem workflow_moot_reason (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) :
    (f.moot.kind = ObligationStep → f.moot.by_ = Core.EntrySuperseded ∨ f.moot.by_ = Core.RunEnd ∨
      f.moot.by_ = Core.NoLongerWanted ∧ ∃ o, (o ∈ s.owed ∨ OwedBy (step s e).2 o) ∧
        f.moot.subject = subjectOf s.issue o.task o.place o.role o.entry ∧ f.moot.episode = o.effect ∧
        LeaveCause s e o) ∧
      (f.moot.kind = "start" → StartWithdrawalWord f.moot.by_) ∧
      (f.moot.kind = "round" → f.moot.by_ = Core.NoLongerWanted) := by
  rcases (step_good s e).2.2 f hf hk with ⟨o, ho, hm, h⟩ | ⟨hs, _, _, hw⟩ | ⟨hr, _, hby, _⟩
  · have hstep : f.moot.kind = ObligationStep := by rw [hm]
    refine ⟨fun _ => ?_, fun hs => ?_, fun hs => ?_⟩
    · rcases h with h | h | h
      · exact Or.inl h.1
      · exact Or.inr (Or.inl h.1)
      · exact Or.inr (Or.inr ⟨h.1, o, ho, by rw [hm], by rw [hm], h.2⟩)
    · rw [hstep] at hs
      exact absurd hs (by decide)
    · rw [hstep] at hs
      exact absurd hs (by decide)
  · refine ⟨fun hp => ?_, fun _ => hw.word, fun hp => ?_⟩
    · rw [hs] at hp
      exact absurd hp (by decide)
    · rw [hs] at hp
      exact absurd hp (by decide)
  · refine ⟨fun hp => ?_, fun hp => ?_, fun _ => hby⟩
    · rw [hr] at hp
      exact absurd hp (by decide)
    · rw [hr] at hp
      exact absurd hp (by decide)

theorem step_rest {s : State} {e : Event} (h1 : e.kind ≠ EventReport) (h2 : e.kind ≠ EventDelivered)
    (h3 : e.kind ≠ EventPullRequest) (h4 : e.kind ≠ EventAgentAvailable)
    (h7 : e.kind ≠ EventAwaitAgent) (h8 : e.kind ≠ EventSettle) (h9 : e.kind ≠ EventSettleStart)
    (h6 : ¬ (e.kind = EventWorkPoint ∧ e.point.kind = "start")) (h10 : e.kind ≠ EventSignOff)
    (h11 : e.kind ≠ EventBackward) (h12 : e.kind ≠ EventRetry) (h13 : e.kind ≠ EventWorkerLost) :
    step s e = (s, []) := by
  have h6' : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [Bool.eq_false_iff]
    intro h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact h6 h
  simp only [step, beq_eq_false_iff_ne.mpr h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3,
    beq_eq_false_iff_ne.mpr h4, beq_eq_false_iff_ne.mpr h7, beq_eq_false_iff_ne.mpr h8,
    beq_eq_false_iff_ne.mpr h9, h6', beq_eq_false_iff_ne.mpr h10, beq_eq_false_iff_ne.mpr h11,
    beq_eq_false_iff_ne.mpr h12, beq_eq_false_iff_ne.mpr h13, Bool.false_eq_true, ↓reduceIte]

/-- A lost worker moots nothing: it owes the step's entry, tells the issue's owner that its restarts stopped, or
changes nothing. -/
theorem workerLost_noMoot (s : State) (t : Core.Time) (w : WorkerLost) :
    ∀ f ∈ (workerLost s t w).2, f.kind ≠ EffectMoot := by
  intro f hf
  unfold workerLost at hf
  rcases S6Judge.workerLostJudge_shape s t w with hj | ⟨o, p, hj⟩ | ⟨o, p, l, hj⟩ <;> rw [hj] at hf
  · exact absurd hf List.not_mem_nil
  · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
    rw [S6Judge.restartOut_reowe_eq, hk, owe_eq] at hf
    simp only [owedEffects, List.nil_append, List.mem_cons, List.mem_singleton, List.not_mem_nil, or_false] at hf
    rcases hf with rfl | rfl
    · exact (show EffectOweEntry ≠ EffectMoot by decide)
    · exact (show EffectOpen ≠ EffectMoot by decide)
  · obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq { s, effects := [], «at» := t } (some p)
    rw [S6Judge.restartOut_stopped_eq, hk, emit_eq] at hf
    simp only [List.nil_append, List.mem_singleton] at hf
    subst hf
    exact (show EffectNotice ≠ EffectMoot by decide)

/--
C5 (c): a `Moot` comes only at a `Withdrawing` event. A step obligation's moot names a task owed
before the step or in it, by `entry superseded` where the step owes that task's place and role again or holds its
start, asks it to rejoin, takes its merge, or enters a merge place after the pull request merged into its issue
base; or by `run end` where a settle ends its run. A held start's
moot names a start open in the input or held earlier in the step, withdrawn by its event: an agent-available fact
that finds it stale, or a new entry of its task.
-/
theorem moot_only_at_withdrawal : MootOnlyAtWithdrawal step := by
  intro s e f hf hk
  refine ⟨?_, (step_good s e).2.2 f hf hk⟩
  by_cases h1 : e.kind = EventReport
  · exact Or.inl h1
  by_cases h2 : e.kind = EventDelivered
  · exfalso
    simp only [step, beq_eq_false_iff_ne.mpr h1, h2, beq_self_eq_true, Bool.false_eq_true, ↓reduceIte, closeOwed_eq,
      List.nil_append] at hf
    exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
  by_cases h3 : e.kind = EventPullRequest
  · exact Or.inr (Or.inl h3)
  by_cases h4 : e.kind = EventAgentAvailable
  · exact Or.inr (Or.inr (Or.inl h4))
  by_cases h6 : e.kind = EventWorkPoint ∧ e.point.kind = "start"
  · exact Or.inr (Or.inr (Or.inr (Or.inl h6)))
  by_cases h7 : e.kind = EventAwaitAgent
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h7))))
  by_cases h8 : e.kind = EventSettle
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h8)))))
  by_cases h9 : e.kind = EventSettleStart
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h9))))))
  by_cases h10 : e.kind = EventSignOff
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h10)))))))
  by_cases h11 : e.kind = EventBackward
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h11))))))))
  by_cases h12 : e.kind = EventRetry
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h12))))))))
  by_cases h13 : e.kind = EventWorkerLost
  · exfalso
    have hw : (e.kind == EventWorkPoint) = false := beq_eq_false_iff_ne.mpr (by rw [h13]; decide)
    have h6' : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by rw [hw, Bool.false_and]
    have hs : step s e = workerLost s e.«at» e.workerLost := by
      simp only [step, beq_eq_false_iff_ne.mpr h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3,
        beq_eq_false_iff_ne.mpr h4, beq_eq_false_iff_ne.mpr h7, beq_eq_false_iff_ne.mpr h8,
        beq_eq_false_iff_ne.mpr h9, h6', beq_eq_false_iff_ne.mpr h10, beq_eq_false_iff_ne.mpr h11,
        beq_eq_false_iff_ne.mpr h12, show (e.kind == EventWorkerLost) = true from beq_iff_eq.mpr h13,
        Bool.false_eq_true, ↓reduceIte]
    rw [hs] at hf
    exact workerLost_noMoot s e.«at» e.workerLost f hf hk
  · exfalso
    rw [step_rest h1 h2 h3 h4 h7 h8 h9 h6 h10 h11 h12 h13] at hf
    exact List.not_mem_nil hf

/--
C5 (d): the work point of a step's delivery or of a notice changes nothing and emits nothing; the work
point of a held start closes only that start, `started`.
-/
theorem work_point_closes_nothing : WorkPointClosesNothing step := by
  intro s e hk
  refine ⟨fun hs => step_rest (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    (fun h => hs h.2) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide),
    fun f hf hc => ?_⟩
  rcases (step_good s e).2.1 f hf hc with ⟨_, _, _, ⟨_, he, _⟩ | ⟨_, he, _⟩⟩ | ⟨hs, ho, w, hn, hat⟩
  · exact absurd (hk.symm.trans he) (by decide)
  · exact absurd (hk.symm.trans he) (by decide)
  · rcases hat with ⟨he, _⟩ | ⟨_, _, hep, hsub⟩
    · exact absurd (hk.symm.trans he) (by decide)
    · exact ⟨hs, hn.2.2.1.trans hep.symm, hsub.symm, ho⟩

/-! ### A report refused unspent, sent again -/

theorem noOpen_refuse {s : State} {t : Core.Time} {status : Int64} {code w : String} {unspent : Bool} :
    ∀ f ∈ (refuse { s, effects := [], «at» := t } status code w unspent).2, f.kind ≠ EffectOpen := by
  intro f hf
  simp only [refuse, emit, List.nil_append, List.mem_singleton] at hf
  rw [hf]
  exact (show EffectRefuse ≠ EffectOpen by decide)


theorem noOpen_refuse_resend {s : State} {t : Core.Time} {o : Owe} {status : Int64} {code w : String} :
    ∀ f ∈ (refuse (emit { s, effects := [], «at» := t }
      { (default : Effect) with kind := EffectOweEntry, owe := o }).2 status code w).2, f.kind ≠ EffectOpen := by
  intro f hf
  simp only [refuse, emit, List.nil_append, List.mem_append, List.mem_singleton] at hf
  rcases hf with rfl | rfl <;> simp [EffectOweEntry, EffectRefuse, EffectOpen]
theorem noOpen_refuseSpent {st : Stepping} {r : Report} {code w : String} (h : ∀ f ∈ st.effects, f.kind ≠ EffectOpen) :
    ∀ f ∈ (refuseSpent st r code w).2, f.kind ≠ EffectOpen := by
  intro f hf
  simp only [refuseSpent, refuse, spend, emit, List.mem_append, List.mem_singleton] at hf
  rcases hf with hf | hf
  · exact h f hf
  · rw [hf]
    exact (show EffectRefuse ≠ EffectOpen by decide)

theorem noOpen_refShape {s : State} {t : Core.Time} {r : Report} {out : State × List Effect} (h : RefShape s t r out) :
    ∀ f ∈ out.2, f.kind ≠ EffectOpen := by
  rcases h with ⟨code, w, rfl⟩ | ⟨status, code, w, rfl⟩
  · exact noOpen_refuseSpent (by simp)
  · exact noOpen_refuse

/-- Rule 3's answer to a report that serves no run: a refusal, unspent, whichever its code. -/
theorem servesNoRun_shape {s : State} {t : Core.Time} {T : Task} {r : Report} :
    ∃ code w, servesNoRun { s, effects := [], «at» := t } T r = refuse { s, effects := [], «at» := t } 409 code w := by
  unfold servesNoRun
  simp only [Id.run_pure, Id.run_bind, id_pure, id_run]
  split
  · exact ⟨_, _, rfl⟩
  · split
    · exact ⟨_, _, rfl⟩
    · exact ⟨_, _, rfl⟩

theorem spent_ne {s : State} {r : Report} {code w : String} (hA : (appliedOf s.applied r.key).2 = false) {t : Core.Time} :
    (refuseSpent { s, effects := [], «at» := t } r code w).1.applied ≠ s.applied :=
  putApplied_ne (b := r.body) hA

/-- `s'` is `s` but for its effect counter and its owed tasks, which no rule that refuses a report reads: a
refusal's output state, whose predicates the proof below reads through these lemmas rather than by unfolding
the refusal against `s`. -/
def SameBut (s s' : State) : Prop := s' = { s with lastEffect := s'.lastEffect, owed := s'.owed }

theorem NoRun.same {s s' : State} {r : Report} (hs : SameBut s s') (h : NoRun s r) : NoRun s' r := by
  rw [hs]; exact h

theorem AnotherAuthor.same {s s' : State} {r : Report} (hs : SameBut s s') (h : AnotherAuthor s r) :
    AnotherAuthor s' r := by
  rw [hs]; exact h

/-- `s'` is `s` but for its effect counter: a refusal that owes nothing. Rule 7a and `runsAt` read the owed tasks
(LEGION 2026-12-19, #10082 design row 3), so the cases from rule 7a on carry across such a refusal; 8c's owe of the
current entry keeps them too (`StaleEntryBehind.owe`). -/
def SameOwed (s s' : State) : Prop := s' = { s with lastEffect := s'.lastEffect }

theorem StaleEntryAhead.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : StaleEntryAhead s r) :
    StaleEntryAhead s' r := by
  rw [hs]; exact h

theorem StaleEntryBehind.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : StaleEntryBehind s r) :
    StaleEntryBehind s' r := by
  rw [hs]; exact h

theorem Judged.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : Judged s r) : Judged s' r := by
  rw [hs]; exact h

theorem RefusedLater.same {s s' : State} {r : Report} (hs : SameOwed s s') (h : RefusedLater s r) :
    RefusedLater s' r := by
  rw [hs]; exact h

/-- A run `entryRun` reads, or none. -/
theorem entryRun_mem_or (runs : List Run) (T : String) (P : Int64) (R : String) :
    entryRun runs T P R = (default, false) ∨ (entryRun runs T P R).1 ∈ runs := by
  rw [EntryZeroRuns.entryRun_top]
  rcases h : CaseRules.topOf (EntryZeroRuns.atStep T P R) (fun a b => decide (a.entry > b.entry)) runs with _ | v
  · exact Or.inl rfl
  · exact Or.inr (EntryZeroRuns.topOf_spec h).1

/-- No run of a task, place and role is above the one `entryRun` reads there. -/
theorem entryRun_ge {runs : List Run} {T : String} {P : Int64} {R : String} {q : Run} (hq : q ∈ runs)
    (ht : q.task = T) (hp : q.place = P) (hr : q.role = R) : q.entry ≤ (entryRun runs T P R).1.entry := by
  rw [EntryZeroRuns.entryRun_top]
  have hqa : EntryZeroRuns.atStep T P R q = true := by simp [ht, hp, hr]
  have hsome := EntryZeroRuns.topOf_isSome (q := EntryZeroRuns.atStep T P R) CaseRules.weak_entry runs
  rw [List.any_eq_true.2 ⟨q, hq, hqa⟩] at hsome
  obtain ⟨v, hv⟩ := Option.isSome_iff_exists.1 hsome
  obtain ⟨-, -, hvtop⟩ := EntryZeroRuns.topOf_spec hv
  have h := hvtop q hq hqa
  rw [hv]
  simp only [decide_eq_false_iff_not, gt_iff_lt, Int64.not_lt] at h
  exact h

/-- The run a report is read against is a run of the state, or no run (place 0). -/
theorem caseEntry_mem (s : State) (r : Report) : (Case.entry s r).place = 0 ∨ Case.entry s r ∈ s.runs := by
  simp only [Case.entry, Case.entryOf]
  split
  · rw [CaseRules.roleEntryRun_rule]
    rcases h : CaseRules.latestOfRole s.runs r.role with _ | v
    · exact Or.inl rfl
    · exact Or.inr (List.mem_of_find?_eq_some (by unfold CaseRules.latestOfRole at h; exact h))
  · rcases entryRun_mem_or s.runs (Case.task s r).id (Case.place s r) r.role with h | h
    · left; simp only [Case.entryAt, h]; try rfl
    · exact Or.inr h

/-- 8c's owe of the current entry (`staleOwe`): an owed task of the run the report is read against. -/
def EntryOwed (s : State) (r : Report) (x : Owed) : Prop :=
  x.task = (Case.entry s r).task ∧ x.place = (Case.entry s r).place ∧ x.role = (Case.entry s r).role ∧
    x.entry = (Case.entry s r).entry

/-- An owe of the current entry adds no start above it: rule 7a reads the same. -/
theorem supersedes_owe {s : State} {r : Report} {L : Core.EffectID} {x : Owed} (hx : EntryOwed s r x) :
    Supersedes { s with owed := s.owed ++ [x], lastEffect := L } r ↔ Supersedes s r := by
  unfold Supersedes
  rw [supersedingEntry_gt_iff, supersedingEntry_gt_iff]
  constructor
  · rintro ⟨o, ho, h1, h2, h3, h4⟩
    rcases List.mem_append.1 ho with ho | ho
    · exact ⟨o, ho, h1, h2, h3, h4⟩
    · rw [List.mem_singleton.1 ho] at h4
      have h5 : (Case.entry s r).entry < (Case.entry s r).entry := by rw [hx.2.2.2] at h4; exact h4
      simp [Int64.lt_iff_toInt_lt] at h5
  · rintro ⟨o, ho, h1, h2, h3, h4⟩
    exact ⟨o, List.mem_append_left _ ho, h1, h2, h3, h4⟩

/-- An owe of the current entry adds no start above any task's run: `runsAt` reads the same. -/
theorem runsAt_owe {s : State} {r : Report} {L : Core.EffectID} {x : Owed} (hx : EntryOwed s r x) (p : Phase)
    (R : String) : runsAt { s with owed := s.owed ++ [x], lastEffect := L } p R = runsAt s p R := by
  rw [CaseRules.runsAt_rule, CaseRules.runsAt_rule]
  congr 1
  apply propext
  unfold CaseRules.RunsAt CaseRules.RunsItsStep
  constructor
  · rintro ⟨u, hu, h1, h2, hw, hall⟩
    exact ⟨u, hu, h1, h2, hw, fun o ho => hall o (List.mem_append_left _ ho)⟩
  · rintro ⟨u, hu, h1, h2, hw, hall⟩
    refine ⟨u, hu, h1, h2, hw, fun o ho ht hp hr => ?_⟩
    rcases List.mem_append.1 ho with ho | ho
    · exact hall o ho ht hp hr
    · rw [List.mem_singleton.1 ho] at ht hp hr ⊢
      rcases caseEntry_mem s r with h0 | hm
      · exfalso
        have hu0 : u.«at» = 0 := hp.symm.trans (hx.2.1.trans h0)
        rw [hu0] at h2
        simp [CaseRules.stepOf] at h2
      · have hk1 : (Case.entry s r).task = u.id := hx.1.symm.trans ht
        have hk2 : (Case.entry s r).place = u.«at» := hx.2.1.symm.trans hp
        have hk3 : (Case.entry s r).role = R := hx.2.2.1.symm.trans hr
        rw [hx.2.2.2, show (CaseRules.runThere s.runs u.id u.«at» R).getD default =
          (entryRun s.runs u.id u.«at» R).1 by rw [CaseRules.entryRun_rule]]
        exact entryRun_ge hm hk1 hk2 hk3

/-- 8c's owe of the current entry keeps a stale report behind it: sent again, it is that case again. -/
theorem StaleEntryBehind.owe {s : State} {r : Report} {L : Core.EffectID} {x : Owed} (hx : EntryOwed s r x)
    (h : StaleEntryBehind s r) : StaleEntryBehind { s with owed := s.owed ++ [x], lastEffect := L } r := by
  obtain ⟨⟨⟨hT, hw, hsup⟩, h1, h2, h3⟩, hra, h4, h5⟩ := h
  refine ⟨⟨⟨hT, hw, fun h' => hsup ((supersedes_owe hx).1 h')⟩, h1, h2, h3⟩, ?_, h4, h5⟩
  rw [runsAt_owe hx]
  exact hra

theorem Case.entry_same {s s' : State} {r : Report} (hs : SameBut s s') : Case.entry s' r = Case.entry s r := by
  rw [hs]; rfl

theorem owes_entry_same {s s' : State} {r : Report} {c : String} (hs : SameBut s s')
    (h : owes s'.owed c (Case.entry s r) = true) : owes s'.owed c (Case.entry s' r) = true := by
  rw [Case.entry_same hs]; exact h

theorem runsFreeAt_same {s s' : State} {r : Report} (hs : SameBut s s') :
    runsFreeAt s'.tasks (Case.entry s' r).task (Case.entry s' r).place =
      runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place := by
  rw [Case.entry_same hs, hs]

/-- C5 (a) for a report refused without spending its key: the same report sent again opens nothing. -/
theorem refused_again_opens_nothing : RefusedAgainOpensNothing step := by
  intro s e he hA hap
  rw [step_report_eq he] at hap ⊢
  rw [step_report_eq he]
  generalize e.«at» = t at hap ⊢
  generalize e.report = r at hA hap ⊢
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h, report_invalidReturnTo h]
    exact noOpen_refuse
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    have h' : NoRun (refuse { s, effects := [], «at» := t } 409 code w).1 r := NoRun.same rfl h
    rw [report_noRun h']
    obtain ⟨code', w', h2⟩ := servesNoRun_shape (s := (refuse { s, effects := [], «at» := t } 409 code w).1) (t := t)
      (T := ((refuse { s, effects := [], «at» := t } 409 code w).1.tasks.getD
        (taskIndex (refuse { s, effects := [], «at» := t } 409 code w).1.tasks r.task).1 default)) (r := r)
    rw [h2]; exact noOpen_refuse
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw] at hap
    exact absurd hap (spent_ne hA)
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw] at hap
    exact absurd hap (spent_ne hA)
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    obtain ⟨w', hw'⟩ := report_author (t := t) (s := (refuse { s, effects := [], «at» := t } 409
      "HANDOFF_NOT_THE_STEPS_WORKER" w).1) (AnotherAuthor.same rfl h)
    rw [hw']
    exact noOpen_refuse
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    have h' : RunSuperseded (refuse { s, effects := [], «at» := t } 409 "HANDOFF_RUN_SUPERSEDED" w).1 r := h
    obtain ⟨w', hw'⟩ := report_superseded (t := t) h'
    rw [hw']
    exact noOpen_refuse
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    obtain ⟨code', w', hw'⟩ := report_ahead (t := t) (s := (refuse { s, effects := [], «at» := t } 409 code w).1)
      (StaleEntryAhead.same rfl h)
    rw [hw']
    exact noOpen_refuse
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    by_cases hf : runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place = true
    · simp only [hf, ↓reduceIte]
      cases ho : owes s.owed r.claim (Case.entry s r)
      · simp only [Bool.false_eq_true, ↓reduceIte]
        obtain ⟨L, hst⟩ : ∃ L, (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1 = { s with
              owed := s.owed ++ [⟨s.lastEffect + 1, r.claim, (Case.entry s r).task, (Case.entry s r).place,
                (Case.entry s r).role, (Case.entry s r).entry⟩],
              lastEffect := L } := ⟨_, rfl⟩
        have h' : StaleEntryBehind (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1 r := by
          rw [hst]
          exact StaleEntryBehind.owe ⟨rfl, rfl, rfl, rfl⟩ h
        obtain ⟨w', hw'⟩ := report_behind (t := t) h'
        have hsame : SameBut s (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1 := rfl
        rw [hw', runsFreeAt_same hsame, hf]
        have ho' : owes (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1.owed r.claim (Case.entry s r) = true := by
          simp only [refuse, emit, owe, owes_eq_any, List.any_append, List.any_cons, List.any_nil, staleOwe,
            beq_self_eq_true, Bool.and_self, Bool.or_true, Bool.or_false]
        have ho'' : owes (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
            "HANDOFF_STALE_ENTRY" w).1.owed r.claim
            (Case.entry (refuse (owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)) 409
              "HANDOFF_STALE_ENTRY" w).1 r) = true := owes_entry_same rfl ho'
        rw [ho'']
        simp only [↓reduceIte]
        exact noOpen_refuse_resend
      · simp only [↓reduceIte]
        have h' : StaleEntryBehind (refuse (emit { s, effects := [], «at» := t }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1 r := StaleEntryBehind.same rfl h
        obtain ⟨w', hw'⟩ := report_behind (t := t) h'
        have hsame : SameBut s (refuse (emit { s, effects := [], «at» := t }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1 := rfl
        rw [hw', runsFreeAt_same hsame, hf]
        have ho'' : owes (refuse (emit { s, effects := [], «at» := t }
            { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
            409 "HANDOFF_STALE_ENTRY" w).1.owed r.claim
            (Case.entry (refuse (emit { s, effects := [], «at» := t }
              { (default : Effect) with kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
              409 "HANDOFF_STALE_ENTRY" w).1 r) = true := owes_entry_same rfl ho
        rw [ho'']
        simp only [↓reduceIte]
        exact noOpen_refuse_resend
    · have hf' : runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place = false := Bool.eq_false_iff.mpr hf
      simp only [hf', Bool.false_eq_true, ↓reduceIte]
      have h' : StaleEntryBehind (refuse { s, effects := [], «at» := t } 409 "HANDOFF_STALE_ENTRY" w).1 r :=
        StaleEntryBehind.same rfl h
      obtain ⟨w', hw'⟩ := report_behind (t := t) h'
      have hsame : SameBut s (refuse { s, effects := [], «at» := t } 409 "HANDOFF_STALE_ENTRY" w).1 := rfl
      rw [hw', runsFreeAt_same hsame, hf']
      simp only [Bool.false_eq_true, ↓reduceIte]
      exact noOpen_refuse
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]
    have h' : StalePlace (refuse { s, effects := [], «at» := t } 409 "HANDOFF_NOT_CURRENT_STEP" w).1 r := h
    obtain ⟨w', hw'⟩ := report_stalePlace (t := t) h'
    rw [hw']
    exact noOpen_refuse
  · have hS := report_later (t := t) hJ hRL
    rcases hS with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw] at hap
      exact absurd hap (spent_ne hA)
    · rw [hw]
      exact noOpen_refShape (report_later (t := t)
        (s := (refuse { s, effects := [], «at» := t } status code w).1) (Judged.same rfl hJ) (RefusedLater.same rfl hRL))
  · obtain ⟨st, hout, hok⟩ := taken_ok (e := NewReport t r) h rfl
    have ha : (report s t r).1.applied = putApplied s.applied { key := r.key, report := r.body } := by
      rw [show report s t r = _ from hout]
      exact hok.applied
    rw [ha] at hap
    exact absurd hap (putApplied_ne hA)

/-! ## Coverage: each statement's cases occur -/

namespace C5Witness

def line : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" },
    { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v" } ]

def run (place : Int64) (role claim : String) (entry : Int64) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry, given := true }

def runs : List Run := [run 1 Planner "p" 1, run 2 Implementer "i" 1, run 3 Tester "t" 1, run 4 Reviewer "v" 1]

/-- Task `a` running at `place`, each step before it and its own entered once. -/
def at_ (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with id := "a", line, «at» := place, state := TaskRunning }],
    runs := runs.take place.toNatClampNeg }

/-- The report of `role`'s claim at entry `entry`. -/
def by_ (role claim : String) (entry : Int64) (body : String) (verdict : String := "") : Report :=
  { (default : Report) with
    key := role ++ "-" ++ toString entry, claim, role, task := "a", generation := 3, serving := 3, entry,
    commit := "h2", body, verdict, record := "rec",
    version := 1, session := "s" }

def planner : Report := by_ Planner "p" 1 "{}"

/-- At testing, the tester's phase entered again (entry 2) by a move that did not move it back. -/
def reentered : State := { at_ 3 with runs := (at_ 3).runs ++ [run 3 Tester "t" 2] }

/-- The tester's pass of entry 1 at a head the record does not hold. -/
def staleTester : Report := { by_ Tester "t" 1 "{}" VerdictPass with commit := "h1" }

/-- A task whose first step, an auditor's step, has no implementing step before it. -/
def auditing : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with
      id := "b", «at» := 1, state := TaskRunning,
      line := [ { (default : LineStep) with phase := StepPhase, role := "auditor", claim := "x" },
                { (default : LineStep) with
                  phase := Implementing, role := Implementer, claim := "i", implements := true } ] }],
    runs := [{ (default : Run) with
      task := "b", place := 1, role := "auditor", claim := "x", entry := 1, given := true }] }

def auditorFail : Report :=
  { (default : Report) with
    key := "x-fail", claim := "x", role := "auditor", task := "b", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict := VerdictFail }

def owedAt (place : Int64) (role claim : String) (task : String := "a") : Owed :=
  { effect := 9, claim, task, place, role, entry := 1 }

def owing (s : State) (o : Owed) : State := { s with owed := [o], lastEffect := 9 }

def kinds (effs : List Effect) : List EffectKind := effs.map (·.kind)

def mergedWithOwed : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with
      id := "a", «at» := 1, state := TaskRunning, pullState := PullRequestMerged
      line := [{ (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
               { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }] }]
    pullRequest := { (default : PullRequest) with state := PullRequestMerged }
    owed := [{ effect := 9, claim := "m", task := "a", place := 2, role := Merger, entry := 1 }]
    lastEffect := 9 }

/-- Task `a`'s implementer step runs as planned agent `x`, which task `b`'s running step holds. -/
def busyLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with
      phase := Implementing, role := Implementer, claim := "i", implements := true, agent := "x" } ]

def busy : State :=
  { at_ 1 with
    tasks := [{ (default : Task) with id := "a", line := busyLine, «at» := 1, state := TaskRunning },
              { (default : Task) with
                id := "b", «at» := 1, state := TaskRunning,
                line := [{ (default : LineStep) with
                  phase := Implementing, role := Implementer, claim := "j", implements := true, agent := "x" }] }] }

/-- After the planner's pass, task `a` holds its start (episode 1) for agent `x`. -/
def waiting : State := (step busy (NewReport 200 planner)).1

/-- `waiting` once task `b` has passed, so agent `x` is free. -/
def freed : State :=
  { waiting with tasks := waiting.tasks.map fun t => if t.id == "b" then { t with state := TaskPassed } else t }

/-- The work point of task `a`'s held start. -/
def startPoint : Event := NewWorkPoint 300 "start" (startSubject "L-7" "a" 2 Implementer) 1

/-- Task `a`'s implementer start at place 2, as the engine hands it over at an `AwaitAgent`. -/
def implStart : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "a", place := 2, phase := Implementing }

/-- Task `a` at place 2 with another task's claim running under its agent, as the record's snapshot holds it: the
hand-off of `implStart` finds the agent busy and waits. With no such claim at work (`at_ 2`) the same hand-off is
free and the start is owed at once. -/
def busyAt2 : State :=
  { at_ 2 with
    runningAgentsKnown := true,
    runningAgents := [{ task := "z", place := 1, agent := "", claimAgent := "i", childrenHeld := false }] }

/-- The start task `a` holds in `waiting` (episode 1), handed over again. -/
def heldAgain : Event := NewAwaitAgent 300 (waiting.agentWaiters.getD 0 default).start

/-- Task `a` at place 2, owed its implementer step (entry 1), with an open run of that step of generation 2, which
generation 3 finds over. -/
def overRun : State :=
  { owing (at_ 2) (owedAt 2 Implementer "i") with
    openRuns := [{ generation := 2, task := "a", place := 2, role := Implementer, claim := "i", entry := 1,
                   retroOpen := false }] }

/-- A start of task `b` at place 9 about to begin: the settle before it ends `overRun`'s run. -/
def startingElsewhere : Event := NewSettleStart 300 "b" 9

end C5Witness

open C5Witness

theorem merged_with_owed_counterexample :
    ((mergedWithOwed.tasks.getD 0 default).line.all
      (fun line => line.phase != Merging || !line.implements)) = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectMoot = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectTakeMerge = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectOweTask = false ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectJoin = false := by
  decide +kernel

theorem merge_take_cause_coverage :
    MergeTakeCause mergedWithOwed (step mergedWithOwed (NewReport 200 planner)).2 (owedAt 2 Merger "m") := by
  refine ⟨⟨((step mergedWithOwed (NewReport 200 planner)).2.getD 2 default), ?_, ?_, ?_, ?_, ?_⟩,
    mergedWithOwed.tasks.getD 0 default, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem merge_base_cause_coverage :
    MergeBaseCause PullRequestMergeWitness.mergedIntoBase PullRequestMergeWitness.plannerReport
      (owedAt 2 Merger "m") := by
  refine ⟨(PullRequestMergeWitness.mergedIntoBase.tasks.getD 0 default), ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide

def OldMootOnlyAtWithdrawal (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot →
    (e.kind = EventReport ∨ e.kind = EventPullRequest) ∧
    ∃ o, (o ∈ s.owed ∨ OwedBy (stepFn s e).2 o) ∧
      f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                 episode := o.effect, by_ := f.moot.by_ } ∧
      (f.moot.by_ = Core.EntrySuperseded ∧
        (∃ g ∈ (stepFn s e).2, g.kind = EffectOweTask ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧ g.owe.role = o.role ∨
          g.kind = EffectJoin ∧ g.join.task = o.task))

theorem merged_with_owed_refutes_old_moot_contract : ¬ OldMootOnlyAtWithdrawal step := by
  intro h
  have hno : ∀ g ∈ (step mergedWithOwed (NewReport 200 planner)).2,
      ¬ (g.kind = EffectOweTask ∨ g.kind = EffectJoin) := by
    decide +kernel
  obtain ⟨-, o, -, -, -, g, hg, hk⟩ :=
    h mergedWithOwed (NewReport 200 planner)
      ((step mergedWithOwed (NewReport 200 planner)).2.getD 0 default) (by decide +kernel) (by decide +kernel)
  exact hno g hg (hk.imp (fun h => h.1) (fun h => h.1))

/--
Each trigger of C5 (a) occurs: a planner's pass owes the implementer's task (`owe_task`), a stale
tester's pass owes its current entry again (`owe_entry`), and a busy agent's start is held
(`await_agent`), each followed by its `Open`; a taken report occurs.
-/
theorem open_once_coverage :
    (kinds (step (at_ 1) (NewReport 200 planner)).2).take 2 = [EffectOweTask, EffectOpen] ∧
    (expects (at_ 1) ((step (at_ 1) (NewReport 200 planner)).2.getD 0 default)).isSome ∧
    (kinds (step reentered (NewReport 200 staleTester)).2).take 2 = [EffectOweEntry, EffectOpen] ∧
    (kinds (step busyAt2 (NewAwaitAgent 300 implStart)).2).take 2 =
      [EffectAwaitAgent, EffectOpen] ∧
    (expects busyAt2
      ((step busyAt2 (NewAwaitAgent 300 implStart)).2.getD 0 default)).isSome ∧
    (kinds (step (at_ 2) (NewAwaitAgent 300 implStart)).2).take 2 = [EffectOweTask, EffectOpen] ∧
    (expects (at_ 2)
      ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.getD 0 default)).isSome ∧
    Taken (at_ 1) planner := by
  decide +kernel

theorem resend_opens_nothing_coverage :
    let first := step reentered (NewReport 200 staleTester)
    let second := step first.1 (NewReport 200 staleTester)
    first.1.owed = second.1.owed ∧
    (second.2.getD 0 default).owe.resent = true ∧
    kinds second.2 = [EffectOweEntry, EffectRefuse] := by
  decide +kernel

/--
A report refused without spending its key occurs that opens the first time: the stale tester's pass
owes its current entry with its `Open`, leaves the keys as they were, and sent again opens nothing. A merger's repeat
of the completion its receipt holds is refused unspent too (`Workflow.repeated_receipt_refused`, `Proofs.lean`).
-/
theorem refused_again_opens_nothing_coverage :
    (step reentered (NewReport 200 staleTester)).1.applied = reentered.applied ∧
    (kinds (step reentered (NewReport 200 staleTester)).2).contains EffectOpen ∧
    ¬ (kinds (step (step reentered (NewReport 200 staleTester)).1 (NewReport 200 staleTester)).2).contains
      EffectOpen := by
  decide +kernel

/-- A delivered event closes its owed task `delivered`, and a taken report closes its run's `advanced`. -/
theorem close_only_at_outcome_coverage :
    (step (owing (at_ 2) (owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Delivered) ∧
    (step (owing (at_ 1) (owedAt 1 Planner "p")) (NewReport 200 planner)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Advanced) := by
  decide +kernel

/--
A return to a step withdraws the task owed there by `Core.EntrySuperseded`, and a settle's run end
withdraws the task owed for the run by `Core.RunEnd`. No step withdraws by `Core.TaskStopped` any
more (`NoStop`).
-/
theorem moot_only_at_withdrawal_coverage :
    (step (owing (at_ 3) (owedAt 2 Implementer "i")) (NewReport 200 (by_ Tester "t" 1 "{}" VerdictFail))).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded) ∧
    (step overRun (NewSettle 300)).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) := by
  decide +kernel

/-- A work point names an owed task's episode while that task is owed. -/
theorem work_point_closes_nothing_coverage :
    (NewWorkPoint 300 ObligationStep (subjectOf "L-7" "a" 2 Implementer 1) 9).kind = EventWorkPoint ∧
    (owing (at_ 2) (owedAt 2 Implementer "i")).owed.any (fun o => o.effect == 9) := by
  decide

/-- An entry whose agent is busy holds its start: `await_agent`, then at once its `Open` of kind `start`. -/
theorem start_open_coverage :
    (kinds (step busy (NewReport 200 planner)).2).take 2 = [EffectAwaitAgent, EffectOpen] ∧
    expects busy ((step busy (NewReport 200 planner)).2.getD 0 default) =
      some ((step busy (NewReport 200 planner)).2.getD 1 default).open := by
  decide +kernel

/-- Once the agent is free, an agent-available fact of the generation, or the start's work point,
closes the held start `started`. -/
theorem start_close_coverage :
    (step freed (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) ∧
    (step freed startPoint).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 1 &&
        f.close.outcome == Core.Started) := by
  decide +kernel

/-- An agent-available fact of the generation that finds a held start stale moots it by its word: task `a` gone from
`waiting`, its start (episode 1) is mooted `task_withdrawn`. -/
theorem start_moot_coverage :
    (step { waiting with tasks := waiting.tasks.filter (·.id != "a") } (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 1 &&
        f.moot.by_ == Core.TaskWithdrawn) := by
  decide +kernel

/-- C5 (d) as stated before the port: every work point changes nothing. -/
def OldWorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → stepFn s e = (s, [])

/-- The held start's work point, once its agent is free, closes the start and owes its task. -/
theorem start_point_refutes_old_work_point_contract : ¬ OldWorkPointClosesNothing step := by
  intro h
  have hr := congrArg (fun r => r.2.length) (h freed startPoint rfl)
  exact absurd hr (by decide +kernel)


/-- An `AwaitAgent` whose agent is busy holds the start it is handed: one `await_agent` and exactly one `Open`, a
start's. -/
theorem await_agent_coverage :
    (kinds (step busyAt2 (NewAwaitAgent 300 implStart)).2) = [EffectAwaitAgent, EffectOpen] ∧
    ((step busyAt2 (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 := by
  decide +kernel

/-- An `AwaitAgent` whose agent is free owes the start at once: one `owe_task` from the agent's wait and exactly
one `Open`, its step obligation, with no wait left behind. -/
theorem await_agent_free_coverage :
    (kinds (step (at_ 2) (NewAwaitAgent 300 implStart)).2) = [EffectOweTask, EffectOpen] ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.getD 0 default).owe.fromAgentWait = true ∧
    (step (at_ 2) (NewAwaitAgent 300 implStart)).1.agentWaiters = [] := by
  decide +kernel

/-- The same start handed over again while task `a` holds it: nothing changes. -/
theorem await_agent_again_coverage : step waiting heldAgain = (waiting, []) := by
  decide +kernel

/-- A settle before a start ends a run of another generation, withdrawing as run end the task still owed for it,
and leaves nothing owed for it. -/
theorem run_end_coverage :
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectEndStep && f.step.result == ResultStopped &&
      f.step.entry == 1) ∧
    (step overRun startingElsewhere).1.owed = [] := by
  decide +kernel

/-- Task `a` at its owner's acceptance (place 2), after a reviewer's step and before its retro. -/
def signedA : Task :=
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning,
    line := [ { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r" },
              { (default : LineStep) with
                phase := Accepting, role := Architect, claim := "L-1/architect", owner := true },
              { (default : LineStep) with phase := Retro, role := Implementer, claim := "i" } ] }

/-- `auditing`, with task `a` signed off at its acceptance (its acceptance's row completed, as the loader presents the
owner's sign-off) and owed its acceptance's step (episode 9), on a plan whose tree does not linger: the state a sign-off
taken while the tree lingered leaves, since the sign-off pass moves nothing while it lingers. -/
def reportSignedState : State :=
  { auditing with
    tasks := auditing.tasks ++ [signedA]
    runs := auditing.runs ++ [{ (default : Run) with
      task := "a", place := 2, role := Architect, claim := "L-1/architect", entry := 1, given := true }]
    rows := [{ (default : Row) with task := "a", place := 2, role := Architect, completed := 200 }]
    owed := [owedAt 2 Architect "L-1/architect" "a"]
    lastEffect := 9 }

/-- The auditor's pass of task `b`. -/
def auditorPassReport : Report := { auditorFail with key := "x-pass", verdict := VerdictPass }

/-- **A taken report moves a task its settle finds signed off** (INFRA-6532 S4): a taken report's settle is the
attestation settle, whose every round begins with the owner's sign-off pass (Go's `settleAttestations`,
`core/workflow/attest.go:1053-1061`, which `step.go:212, 227, 262` call). The auditor's taken pass of task `b` moves
task `a` on from its acceptance to its retro (place 3) and moots `a`'s owed acceptance step (episode 9). That entry of
`a` is a sign-off's (`C5Frames.SignOffEntry`), and no report entry, input return or wait for attestation names it
(`report_signed_off_unentered`), so `C5Frames.EnteredByEvent` reads `SignOffEntry` at a taken report. -/
theorem report_moves_signed_off :
    Taken reportSignedState auditorPassReport ∧
    ((step reportSignedState (NewReport 300 auditorPassReport)).1.tasks.getD 1 default).«at» = 3 ∧
    (step reportSignedState (NewReport 300 auditorPassReport)).2.any
      (fun f => f.kind == EffectMoot && f.moot.episode == 9) = true ∧
    C5Frames.SignOffEntry reportSignedState "a" 3 := by
  unfold C5Frames.SignOffEntry
  decide +kernel

/-- No entry a report names but the sign-off's enters task `a` at any place at `reportSignedState`: the report is task
`b`'s, and the plan does not attest. -/
theorem report_signed_off_unentered (p : Int64) :
    ¬ (C5Frames.ReportEntry reportSignedState auditorPassReport "a" p ∨
      C5Frames.InputReturnEntry reportSignedState "a" p ∨
      C5Frames.WaitingAttestationPlaceCandidate reportSignedState "a" p) := by
  have hb : (Case.task reportSignedState auditorPassReport).id = "b" := by decide +kernel
  rintro (⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩)
  · exact absurd (h.trans hb) (by decide)
  · exact absurd h (by decide)
  · exact absurd h (by decide)

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Workflow.step_good' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_good
/-- info: 'Workflow.report_moves_signed_off' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_moves_signed_off
/-- info: 'Workflow.report_signed_off_unentered' depends on axioms: [propext] -/
#guard_msgs in #print axioms report_signed_off_unentered
/-- info: 'Workflow.endOverRuns_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endOverRuns_pass
/-- info: 'Workflow.settle_start_only_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_only_ends
/-- info: 'Workflow.settle_start_leaves_nothing_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_start_leaves_nothing_owed
/-- info: 'Workflow.await_agent_opens_one_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_opens_one_start
/-- info: 'Workflow.await_agent_opens_at_most_one' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_opens_at_most_one
/-- info: 'Workflow.await_agent_held_changes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_held_changes_nothing
/-- info: 'Workflow.good_awaitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_awaitAgent
/-- info: 'Workflow.good_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_settle
/-- info: 'Workflow.good_settleStart' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_settleStart
/-- info: 'Workflow.Ok.endOverRuns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.endOverRuns
/-- info: 'Workflow.Ok.releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.releaseHeldRetro
/-- info: 'Workflow.Ok.settleSignOffs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.settleSignOffs
/-- info: 'Workflow.Ok.settleAttestations' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.settleAttestations
/-- info: 'Workflow.good_signOff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_signOff
/-- info: 'Workflow.Ok.joinCarried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.joinCarried
/-- info: 'Workflow.await_agent_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_coverage
/-- info: 'Workflow.await_agent_free_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_free_coverage
/-- info: 'Workflow.await_agent_again_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_again_coverage
/-- info: 'Workflow.run_end_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_end_coverage
/-- info: 'Workflow.Ok.enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.enter
/-- info: 'Workflow.Ok.returnWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.returnWork

/-- info: 'Workflow.merge_take_cause_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merge_take_cause_coverage
/-- info: 'Workflow.merge_base_cause_coverage' depends on axioms: [propext] -/
#guard_msgs in #print axioms merge_base_cause_coverage
/--
info: 'Workflow.merged_with_owed_refutes_old_moot_contract' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merged_with_owed_refutes_old_moot_contract

/-- info: 'Workflow.open_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_once
/-- info: 'Workflow.resend_opens_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resend_opens_nothing
/-- info: 'Workflow.resend_opens_nothing_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms resend_opens_nothing_coverage
/-- info: 'Workflow.close_only_at_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_only_at_outcome
/-- info: 'Workflow.workflow_moot_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_moot_kind
/-- info: 'Workflow.workflow_moot_reason' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_moot_reason
/-- info: 'Workflow.moot_only_at_withdrawal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_only_at_withdrawal
/-- info: 'Workflow.work_point_closes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms work_point_closes_nothing
/-- info: 'Workflow.refused_again_opens_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_again_opens_nothing
/-- info: 'Workflow.open_once_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_once_coverage
/-- info: 'Workflow.close_only_at_outcome_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_only_at_outcome_coverage
/-- info: 'Workflow.moot_only_at_withdrawal_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moot_only_at_withdrawal_coverage
/-- info: 'Workflow.work_point_closes_nothing_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms work_point_closes_nothing_coverage
/-- info: 'Workflow.refused_again_opens_nothing_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refused_again_opens_nothing_coverage
/-- info: 'Workflow.Ok.enterReady' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.enterReady
/-- info: 'Workflow.Pending.mootAgentTask' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Pending.mootAgentTask
/-- info: 'Workflow.Pending.okIn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Pending.okIn
/-- info: 'Workflow.taskMoot_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taskMoot_ok
/-- info: 'Workflow.Ok.mootAgentWait' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.mootAgentWait
/-- info: 'Workflow.staleWait_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms staleWait_iff
/-- info: 'Workflow.ok_moot_waitAgent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ok_moot_waitAgent
/-- info: 'Workflow.good_agentAvailable' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_agentAvailable
/-- info: 'Workflow.start_open_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_open_coverage
/-- info: 'Workflow.start_close_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_close_coverage
/-- info: 'Workflow.start_moot_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_moot_coverage
/--
info: 'Workflow.start_point_refutes_old_work_point_contract' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms start_point_refutes_old_work_point_contract

end Workflow
