import Cores.ProgressLine.Workflow.C5Frames
import Cores.ProgressLine.Workflow.C5Reach
import Cores.ProgressLine.Workflow.AgentWaitRules
import Cores.ProgressLine.Workflow.PullRequestMergeWitness
import Cores.ProgressLine.Workflow.Rows.InputsOf
import Cores.ProgressLine.Workflow.SettleWaits

namespace ProgressLine
open _root_.Workflow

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
  obligation. An applied retry emits nothing, and a report the step takes is an applied retry after it.
- (a) `refused_again_opens_nothing`: a report the step refuses without spending its key (rules 2, 4,
  7, 8a, 8b, 8c, 14 to 16, a `returnTo` below 0, a merger's report of no run), sent again, opens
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
`Faults/OpenOnResend.lean`, `Faults/RestartMoots.lean`, `Faults/StartPointClosesOther.lean`,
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

def EventPull (s : State) (e : Event) : PullRequest :=
  if e.kind == EventPullRequest && e.pullRequest.own then e.pullRequest.pullRequest else s.pullRequest

def MergeBaseCause (s : State) (e : Event) (o : Owed) : Prop :=
  let pr := EventPull s e
  pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = true ∧
    ∃ t ∈ s.tasks, t.id = o.task ∧ (stepAt t o.place).1.phase = Merging ∧
      (stepAt t o.place).1.role = o.role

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
Result stopped"). Under the input rule `C5Frames.RunEntryNamesRun` that task, role and entry name one run. LEGION's
rule 2 (INFRA-6532) ends one more run the same way: a merger's run, at its task's own pull request event where that
pull request merged into another issue's branch. -/
def RunEnded (e : Event) (effs : List Effect) (o : Owed) : Prop :=
  ((e.kind = EventSettle ∨ e.kind = EventSettleStart) ∨
      e.kind = EventPullRequest ∧ e.pullRequest.own = true ∧
        e.pullRequest.pullRequest.state = PullRequestMerged ∧ e.pullRequest.pullRequest.mergedIntoIssueBase = true ∧
        o.role = Merger) ∧ 0 < o.entry ∧
    ∃ g ∈ effs, g.kind = EffectEndStep ∧ g.step.result = ResultStopped ∧ g.step.task = o.task ∧
      g.step.role = o.role ∧ g.step.entry = o.entry

/-- A step moot names a task owed before the step or by an owe effect in it, by the cause of its word: an owe or a
held start of its place and role, where the event enters that task at that place (`MergeEntered`) and that role is
the role of the input task's step there (`C5Frames.RoleNamed`); a join of it, at an event that runs the settle pass
(`C5Frames.JoinedByEvent`); a taken merge of its place and role at a merging step of that role, or a merge into the
issue base of it, each where the event enters it there; its attestation wait at its place and role
(`AttestWaitCause`); the end of its run at a settle; or, no longer wanted, its task's move off its place
(`LeaveCause`). No step stops a task (`NoStop`). -/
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
        AttestWaitCause s e o) ∨
     f.moot.by_ = Core.RunEnd ∧ RunEnded e effs o ∨
     f.moot.by_ = Core.NoLongerWanted ∧ LeaveCause s e o)

def StartWithdrawalWord (w : Core.Withdrawal) : Prop :=
  w = Core.EntrySuperseded ∨ w = Core.RunEnd ∨ w = Core.TaskWithdrawn ∨ w = Core.NoLongerWanted

/-- The step enters task `task` again: it owes or holds a step of it, or takes its merge or enters its
merge place after the pull request merged into the issue base, where the event enters it there. -/
def EnteredAgain (s : State) (e : Event) (effs : List Effect) (task : String) : Prop :=
  (∃ g ∈ effs, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = task ∧
    MergeEntered s e task g.owe.place) ∨
  (∃ g ∈ effs, g.kind = EffectTakeMerge ∧ g.step.task = task ∧ MergeEntered s e task g.step.place) ∨
  (EventPull s e).state = PullRequestMerged ∧ (EventPull s e).mergedIntoIssueBase = true ∧
    ∃ t ∈ s.tasks, t.id = task ∧ ∃ place, (stepAt t place).1.phase = Merging ∧ MergeEntered s e task place

/-- The step withdraws task `task` by `by_`: it enters it again (`NoStop`: no step stops a task). -/
def TaskWithdrawnBy (s : State) (e : Event) (effs : List Effect) (task : String) (by_ : Core.Withdrawal) : Prop :=
  by_ = Core.EntrySuperseded ∧ EnteredAgain s e effs task

/-- The step's event withdraws the held start `w` by `by_` (`doc.go`, "Rules of Step"): an agent-available fact of
the state's generation that finds `w` stale by its word (`staleWait`, doc.go 339-340); or a stop or a new entry of
`w`'s task, by its word, and by `RunEnd` where `w` is of a prior generation. -/
def StartWithdrawn (s : State) (e : Event) (effs : List Effect) (w : AgentWaiter) (by_ : Core.Withdrawal) :
    Prop :=
  e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation ∧ by_ ≠ "" ∧ staleWait s w = by_ ∨
    ∃ word, TaskWithdrawnBy s e effs w.task word ∧
      (w.generation = s.generation ∧ by_ = word ∨ w.generation ≠ s.generation ∧ by_ = Core.RunEnd)

/-- A start moot names an open start that the step's event withdraws, by the word of that withdrawal. -/
def StartMootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  f.moot.kind = "start" ∧ ∃ w, NamesStart s effs f.moot.episode f.moot.subject w ∧
    StartWithdrawn s e effs w f.moot.by_

def MootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
  StepMootOK s e effs f ∨ StartMootOK s e effs f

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

/-- The invariant of a stepping of `e` from `s` whose applied keys are `A`. -/
structure Ok (s : State) (e : Event) (A : List Applied) (st : Stepping) : Prop where
  issue : st.s.issue = s.issue
  owner : st.s.owner = s.owner
  applied : st.s.applied = A
  good : Good s e st.effects
  owed : ∀ o ∈ st.s.owed, o ∈ s.owed ∨ OwedBy st.effects o
  lines : C5Frames.LinesFrom s st.s.tasks
  pull : st.s.pullRequest = EventPull s e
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
    (he : expects s f = none) (hl : Paired s l) : Paired s (f :: l) := by sorry

theorem paired_pair {s : State} {f g : Effect} {o : Core.Open} {l : List Effect} (hf : f.kind ≠ EffectOpen)
    (he : expects s f = some o) (hg : g.kind = EffectOpen) (ho : g.open = o) (hl : Paired s l) :
    Paired s (f :: g :: l) := by sorry

theorem paired_append (s : State) : ∀ (l1 l2 : List Effect), Paired s l1 → Paired s l2 → Paired s (l1 ++ l2)
  := by sorry

theorem expects_none {s : State} {f : Effect} (h1 : ¬ (f.kind = EffectOweTask ∨ f.kind = EffectOweEntry))
    (h3 : f.kind ≠ EffectAwaitAgent) : expects s f = none := by sorry

theorem expects_quiet {s : State} {f : Effect} (h : Quiet f) : expects s f = none := by sorry

theorem paired_next (s : State) : ∀ (l : List Effect), Paired s l →
    ∀ (i : Nat) (hi : i < l.length) (o : Core.Open), expects s l[i] = some o →
      ∃ g, l[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o
  := by sorry

theorem paired_prev (s : State) : ∀ (l : List Effect), Paired s l → ∀ (i : Nat) (hi : i < l.length),
    l[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < l.length) (o : Core.Open), j + 1 = i ∧ expects s l[j] = some o ∧ l[i].open = o
  := by sorry

theorem paired_none_next {s : State} {l : List Effect} (hp : Paired s l) (i : Nat)
    (hi : i < l.length) (hn : expects s l[i] = none) (hnext : i + 1 < l.length) :
    l[i + 1].kind ≠ EffectOpen := by sorry

theorem OwedBy.mono {effs l : List Effect} {o : Owed} (h : OwedBy effs o) : OwedBy (effs ++ l) o := by sorry

theorem SameStart.refl (w : AgentWaiter) : SameStart w w := by sorry

theorem SameStart.trans {a b c : AgentWaiter} (h1 : SameStart a b) (h2 : SameStart b c) : SameStart a c := by sorry

theorem HeldIn.mono {effs l : List Effect} {w : AgentWaiter} (h : HeldIn effs w) (hs : ∀ g ∈ effs, g ∈ l) :
    HeldIn l w := by sorry

theorem HeldIn.congr {effs : List Effect} {w0 w : AgentWaiter} (h : HeldIn effs w0) (hs : SameStart w0 w) :
    HeldIn effs w := by sorry

/-- Each held start of `b` is one of `a`, or one an `await_agent` of `tail` holds. -/
def WaitersFrom (a : List AgentWaiter) (tail : List Effect) (b : List AgentWaiter) : Prop :=
  ∀ w ∈ b, (∃ w0 ∈ a, SameStart w0 w) ∨ HeldIn tail w

theorem WaitersFrom.refl (a : List AgentWaiter) (tail : List Effect) : WaitersFrom a tail a := by sorry

theorem WaitersFrom.of_eq {a b : List AgentWaiter} {tail : List Effect} (h : b = a) : WaitersFrom a tail b := by sorry

theorem WaitersFrom.of_sub {a b : List AgentWaiter} {tail : List Effect} (h : ∀ w ∈ b, w ∈ a) :
    WaitersFrom a tail b := by sorry

theorem WaitersFrom.mono {a b : List AgentWaiter} {t t' : List Effect} (h : WaitersFrom a t b)
    (hs : ∀ g ∈ t, g ∈ t') : WaitersFrom a t' b := by sorry

theorem WaitersFrom.trans {a b c : List AgentWaiter} {t : List Effect} (h1 : WaitersFrom a [] b)
    (h2 : WaitersFrom b t c) : WaitersFrom a t c := by sorry

/-- The held starts after a step that kept or added to `a`'s, with effects `effs ++ tail`, are open. -/
theorem waiters_after {s : State} {effs tail : List Effect} {a b : List AgentWaiter}
    (h : ∀ w ∈ a, w.episode = 0 ∨ StartOpen s effs w) (hw : WaitersFrom a tail b) :
    ∀ w ∈ b, w.episode = 0 ∨ StartOpen s (effs ++ tail) w := by sorry

theorem Ok.waitersAppend {s : State} {e : Event} {A : List Applied} {st : Stepping} (h : Ok s e A st)
    (l : List Effect) : ∀ w ∈ st.s.agentWaiters, w.episode = 0 ∨ StartOpen s (st.effects ++ l) w := by sorry

theorem waiters_init (s : State) (effs : List Effect) :
    ∀ w ∈ s.agentWaiters, w.episode = 0 ∨ StartOpen s effs w := by sorry

theorem NamesStart.mono {effs l : List Effect} {ep : Core.EffectID} {sub : String} {w : AgentWaiter}
    (hs : ∀ g ∈ effs, g ∈ l) (h : NamesStart s effs ep sub w) : NamesStart s l ep sub w := by sorry

theorem EnteredAgain.mono {effs l : List Effect} {task : String} (hs : ∀ g ∈ effs, g ∈ l)
    (h : EnteredAgain s e effs task) : EnteredAgain s e l task := by sorry

theorem TaskWithdrawnBy.mono {effs l : List Effect} {task : String} {by_ : Core.Withdrawal}
    (hs : ∀ g ∈ effs, g ∈ l) (h : TaskWithdrawnBy s e effs task by_) : TaskWithdrawnBy s e l task by_ := by sorry

theorem StartWithdrawn.mono {effs l : List Effect} {w : AgentWaiter} {by_ : Core.Withdrawal}
    (hs : ∀ g ∈ effs, g ∈ l) (h : StartWithdrawn s e effs w by_) : StartWithdrawn s e l w by_ := by sorry

theorem StartWithdrawn.word {effs : List Effect} {w : AgentWaiter} {by_ : Core.Withdrawal}
    (h : StartWithdrawn s e effs w by_) : StartWithdrawalWord by_ := by sorry

theorem MootOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l') (h : MootOK s e l f) :
    MootOK s e l' f := by sorry

theorem CloseOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l')
    (h : CloseOK s e l f) : CloseOK s e l' f := by sorry

theorem MootOK.kind {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind = ObligationStep ∨ f.moot.kind = "start" := by sorry

theorem MootOK.not_notice {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind ≠ ObligationNotice := by sorry

theorem good_nil {s : State} {e : Event} : Good s e [] := by sorry

/-- `l` appended after `effs`: its closes are allowed, and its moots are of tasks owed before or in `effs ++ l`. -/
theorem good_append {s : State} {e : Event} {effs l : List Effect} (h1 : Good s e effs) (hp : Paired s l)
    (hc : ∀ f ∈ l, f.kind = EffectClose → CloseOK s e (effs ++ l) f)
    (hm : ∀ f ∈ l, f.kind = EffectMoot → MootOK s e (effs ++ l) f) :
    Good s e (effs ++ l) := by sorry

theorem ok_emit {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hq : Quiet f) : Ok s e A (emit st f).2 := by sorry

theorem ok_resend {s : State} {e : Event} {A : List Applied} {st : Stepping} {o : Owe}
    (h : Ok s e A st) (hr : o.resent = true) :
    Ok s e A (emit st { (default : Effect) with kind := EffectOweEntry, owe := o }).2 := by sorry

theorem ok_owe {s : State} {e : Event} {A : List Applied} {st : Stepping} {k : EffectKind} {o : Owe}
    (h : Ok s e A st) (hk : k = EffectOweTask ∨ k = EffectOweEntry) (hr : o.resent = false) :
    Ok s e A (owe st k o) := by sorry

/-! ## Stepping through the copy's helpers -/

/-- `Ok` of the stepping a `Bool × Stepping` helper returns. -/
def OkP (s : State) (e : Event) (A : List Applied) (p : Bool × Stepping) : Prop := Ok s e A p.2

/-- `Ok` of what a loop's pass hands on. -/
def OkStep (s : State) (e : Event) (A : List Applied) : ForInStep Stepping → Prop
  | .yield y => Ok s e A y
  | .done y => Ok s e A y

theorem ok_ite {s : State} {e : Event} {A : List Applied} {a b : Stepping} {c : Prop} [Decidable c]
    (ha : Ok s e A a) (hb : Ok s e A b) : Ok s e A (if c then a else b) := by sorry

theorem ok_update {s : State} {e : Event} {A : List Applied} {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {planRoles : List String} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool}
    {at' : Core.Time}
    (h : Ok s e A x) (hlines : C5Frames.LinesFrom s tasks) :
    Ok s e A ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests, evidence, told,
      x.s.pullRequest, implementer, movedAt, tasks, runs, rows, x.s.applied, x.s.owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand⟩, x.effects, at'⟩ := by sorry

theorem ok_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping} {k : Stepping → Id Stepping}
    (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → Ok s e A (k y)) : Ok s e A (m >>= k) := by sorry

theorem okP_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)}
    (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → OkP s e A (k y)) : OkP s e A (m >>= k : Id (Bool × Stepping)) := by sorry

theorem ok_pure {s : State} {e : Event} {A : List Applied} {x : Stepping} (h : Ok s e A x) :
    Ok s e A (pure x : Id Stepping) := by sorry

theorem ok_run {s : State} {e : Event} {A : List Applied} {x : Id Stepping} (h : Ok s e A x) : Ok s e A (Id.run x) := by sorry

theorem okP_run {s : State} {e : Event} {A : List Applied} {x : Id (Bool × Stepping)} (h : OkP s e A x) :
    OkP s e A (Id.run x) := by sorry

theorem okP_pure {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} (h : Ok s e A x) :
    OkP s e A (pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem okP_mk {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} (h : Ok s e A x) :
    OkP s e A (b, x) := by sorry

theorem okP_ite {s : State} {e : Event} {A : List Applied} {a b : Id (Bool × Stepping)} {c : Prop} [Decidable c]
    (ha : OkP s e A a) (hb : OkP s e A b) : OkP s e A (if c then a else b) := by sorry

theorem ok_forIn {α : Type} {s : State} {e : Event} {A : List Applied} {init : Stepping} {l : List α}
    {f : α → Stepping → Id (ForInStep Stepping)} (h0 : Ok s e A init)
    (hf : ∀ a ∈ l, ∀ y, Ok s e A y → OkStep s e A (f a y)) : Ok s e A (forIn l init f) := by sorry

/-- `Ok` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def OkStepM (s : State) (e : Event) (A : List Applied) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => Ok s e A z.1
  | .done z => Ok s e A z.1

theorem ok_forIn_fst {α β : Type} {s : State} {e : Event} {A : List Applied} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : Ok s e A init.1)
    (hf : ∀ a ∈ l, ∀ y : Stepping × β, Ok s e A y.1 → OkStepM s e A (f a y)) :
    Ok s e A (Id.run (forIn l init f)).1 := by sorry

theorem ok_bind_fst {β : Type} {s : State} {e : Event} {A : List Applied} {m : Id (Stepping × β)}
    {k : Stepping × β → Id Stepping} (hm : Ok s e A (Id.run m).1)
    (hk : ∀ y : Stepping × β, Ok s e A y.1 → Ok s e A (k y)) : Ok s e A (m >>= k : Id Stepping) := by sorry

theorem okStepM_yield {β : Type} {s : State} {e : Event} {A : List Applied} {a : Stepping} {b : β} (h : Ok s e A a) :
    OkStepM s e A (pure (ForInStep.yield ⟨a, b⟩) : Id _) := by sorry

theorem okStepM_done {β : Type} {s : State} {e : Event} {A : List Applied} {a : Stepping} {b : β} (h : Ok s e A a) :
    OkStepM s e A (pure (ForInStep.done ⟨a, b⟩) : Id _) := by sorry

theorem okStepM_yield_var {β : Type} {s : State} {e : Event} {A : List Applied} {y : Stepping × β}
    (h : Ok s e A y.1) : OkStepM s e A (pure (ForInStep.yield y) : Id _) := by sorry

theorem okStepM_done_var {β : Type} {s : State} {e : Event} {A : List Applied} {y : Stepping × β}
    (h : Ok s e A y.1) : OkStepM s e A (pure (ForInStep.done y) : Id _) := by sorry

theorem okStep_bind {s : State} {e : Event} {A : List Applied} {m : Id Stepping}
    {k : Stepping → Id (ForInStep Stepping)} (hm : Ok s e A m) (hk : ∀ y, Ok s e A y → OkStep s e A (k y)) :
    OkStep s e A (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem okStep_yield {s : State} {e : Event} {A : List Applied} {y : Stepping} (h : Ok s e A y) :
    OkStep s e A (pure (ForInStep.yield y) : Id _) := by sorry

theorem okStep_done {s : State} {e : Event} {A : List Applied} {y : Stepping} (h : Ok s e A y) :
    OkStep s e A (pure (ForInStep.done y) : Id _) := by sorry

theorem okStep_ite {s : State} {e : Event} {A : List Applied} {a b : Id (ForInStep Stepping)} {c : Prop} [Decidable c]
    (ha : OkStep s e A a) (hb : OkStep s e A b) : OkStep s e A (if c then a else b) := by sorry

theorem ok_emit' {s : State} {e : Event} {A : List Applied} {st : Stepping} {f : Effect} (h : Ok s e A st)
    (hq : quietKind f.kind = true) : Ok s e A (emit st f).2 := by sorry

theorem Ok.tellEnded {s : State} {e : Event} {A : List Applied} {st : Stepping} {n : Notice} (h : Ok s e A st) :
    Ok s e A (tellEnded st n) := by sorry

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
    OptOk s e A (Id.run (forIn l init f)).1 := by sorry

theorem okP_bind_early {β : Type} {s : State} {e : Event} {A : List Applied} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptOk s e A (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptOk s e A y.1 → OkP s e A (k y)) :
    OkP s e A (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optOkStep_done {β : Type} {s : State} {e : Event} {A : List Applied} {b : Bool} {x : Stepping} {c : β}
    (h : Ok s e A x) : OptOkStep s e A (pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optOkStep_yield_none {β : Type} {s : State} {e : Event} {A : List Applied} {c : β} :
    OptOkStep s e A (pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optOkStep_yield_same {β : Type} {s : State} {e : Event} {A : List Applied} {o : Option (Bool × Stepping)} {c : β}
    (h : OptOk s e A o) : OptOkStep s e A (pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optOk_some {s : State} {e : Event} {A : List Applied} {o : Option (Bool × Stepping)} {r : Bool × Stepping}
    (h : OptOk s e A o) (hr : o = some r) : OkP s e A (pure r : Id (Bool × Stepping)) := by sorry

theorem optOk_none {s : State} {e : Event} {A : List Applied} : OptOk s e A none := by sorry

/-! ## The busy agent's held start

The functions of the held start, each by its own loop: the waiter-only functions keep every field `Ok`
reads (`Keeps`), and the withdrawals append only start moots (`StartMoots`). -/

/-- A predicate every pass of a loop keeps holds of what the loop hands back. -/
theorem forIn_inv {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by sorry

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

theorem Keeps.refl (a : Stepping) : Keeps a a := by sorry

theorem Keeps.trans {a b c : Stepping} (h1 : Keeps a b) (h2 : Keeps b c) : Keeps a c := by sorry

theorem Ok.keeps {a b : Stepping} (h : Ok s e A a) (hk : Keeps a b) : Ok s e A b := by sorry

theorem waiters_removeAgentWait (st : Stepping) (i : Nat) {tail : List Effect} :
    WaitersFrom st.s.agentWaiters tail (st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1)) := by sorry

theorem keeps_forgetRunningAgent (st : Stepping) (task : String) : Keeps st (forgetRunningAgent st task) := by sorry

theorem forgetRunningAgent_tasks (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.tasks = st.s.tasks := by sorry

theorem keeps_rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Keeps st (rememberRunningAgent st t step claim) := by sorry

theorem keeps_rememberHeldRetroAgent (st : Stepping) (task : String) :
    Keeps st (rememberHeldRetroAgent st task) := by sorry

theorem keeps_removeAgentWait (st : Stepping) (i : Nat) : Keeps st (removeAgentWait st i) := by sorry

theorem keeps_setAgentWaitFailure (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    Keeps st (setAgentWaitFailure st episode failed) := by sorry

theorem Ok.forgetRunningAgent {st : Stepping} {task : String} (h : Ok s e A st) :
    Ok s e A (forgetRunningAgent st task) := by sorry

theorem Ok.rememberRunningAgent {st : Stepping} {t : Task} {step : LineStep} {claim : String} (h : Ok s e A st) :
    Ok s e A (rememberRunningAgent st t step claim) := by sorry

theorem Ok.rememberHeldRetroAgent {st : Stepping} {task : String} (h : Ok s e A st) :
    Ok s e A (rememberHeldRetroAgent st task) := by sorry

theorem Ok.removeAgentWait {st : Stepping} {i : Nat} (h : Ok s e A st) :
    Ok s e A (removeAgentWait st i) := by sorry

theorem Ok.setAgentWaitFailure {st : Stepping} {episode : Core.EffectID} {failed : FailedInput} (h : Ok s e A st) :
    Ok s e A (setAgentWaitFailure st episode failed) := by sorry

theorem paired_moots {s : State} : ∀ {l : List Effect}, (∀ f ∈ l, f.kind = EffectMoot) → Paired s l
  := by sorry

/-- `b` is `a` and then start moots whose `Moot`s satisfy `P`, holding some of `a`'s held starts; no
other field `Ok` reads changes. -/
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

theorem StartMoots.refl (a : Stepping) (P : Core.Moot → Prop) : StartMoots a a P := by sorry

theorem StartMoots.removeAgentWait {a b : Stepping} {P : Core.Moot → Prop} (h : StartMoots a b P) (i : Nat) :
    StartMoots a (removeAgentWait b i) P := by sorry

/-- A held start a moot names, `l.getD i default` with a nonzero episode, is one of `l`. -/
theorem waiter_mem {l : List AgentWaiter} {i : Nat} (h : (l.getD i default).episode ≠ 0) :
    l.getD i default ∈ l := by sorry

theorem StartMoots.mootAgentWait {a b : Stepping} {P : Core.Moot → Prop} (h : StartMoots a b P) (i : Nat)
    (by_ : Core.Withdrawal)
    (hP : P { kind := "start", subject := agentWaitSubject b.s.issue (b.s.agentWaiters.getD i default),
              episode := (b.s.agentWaiters.getD i default).episode, by_ }) :
    StartMoots a (mootAgentWait b i by_) P := by sorry

/-- The start moot `mootAgentTask` emits for a held start of `a`'s task `task`: by `by_`, or by `RunEnd`
where the start is of a prior generation. -/
def TaskMoot (a : Stepping) (task : String) (by_ : Core.Withdrawal) (m : Core.Moot) : Prop :=
  ∃ w ∈ a.s.agentWaiters, w.task = task ∧ w.episode ≠ 0 ∧
    m = { kind := "start", subject := agentWaitSubject a.s.issue w, episode := w.episode,
          by_ := if w.generation != a.s.generation then Core.RunEnd else by_ }

theorem startMoots_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    StartMoots st (mootAgentTask st task by_) (TaskMoot st task by_) := by sorry

theorem mootAgentTask_tasks (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tasks = st.s.tasks := by sorry

/-- An open held start, named by its episode and subject: as the input's start, or as held in `F`. -/
theorem open_names {E F : List Effect} {w : AgentWaiter} (hE : ∀ g ∈ E, g ∈ F) (hep : w.episode ≠ 0)
    (ho : StartOpen s E w) :
    ∃ w', NamesStart s F w.episode (startSubject s.issue w.task w.place w.role) w' ∧ SameStart w' w := by sorry

/-- A start moot of a held start of `a`'s task is `MootOK` in a later list `F` that stops or enters the
task again by the moot's word, where `a`'s held starts are open in `E ⊆ F`. -/
theorem taskMoot_ok {a : Stepping} {task : String} {by_ : Core.Withdrawal} {E F : List Effect} {f : Effect}
    (hi : a.s.issue = s.issue) (hg : a.s.generation = s.generation)
    (hw : ∀ w ∈ a.s.agentWaiters, w.episode = 0 ∨ StartOpen s E w) (hE : ∀ g ∈ E, g ∈ F)
    (hc : TaskWithdrawnBy s e F task by_) (hm : TaskMoot a task by_ f.moot) : MootOK s e F f := by sorry

/-- `st` is `Ok` but for start moots of task `task`'s held starts by `by_`, whose cause, a stop or a new
entry of `task`, the step emits later. -/
def Pending (s : State) (e : Event) (A : List Applied) (task : String) (by_ : Core.Withdrawal) (st : Stepping) :
    Prop :=
  ∃ a, Ok s e A a ∧ StartMoots a st (TaskMoot a task by_)

theorem Pending.of_ok {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ok s e A st) :
    Pending s e A task by_ st := by sorry

theorem Pending.mootAgentTask {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Ok s e A st) :
    Pending s e A task by_ (mootAgentTask st task by_) := by sorry

theorem Pending.issue {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.issue = s.issue := by sorry

theorem Pending.owner {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.owner = s.owner := by sorry

theorem Pending.applied {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.applied = A := by sorry

theorem Pending.pull {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    st.s.pullRequest = EventPull s e := by sorry

theorem Pending.lines {st : Stepping} {task : String} {by_ : Core.Withdrawal} (h : Pending s e A task by_ st) :
    C5Frames.LinesFrom s st.s.tasks := by sorry

theorem Pending.generation {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : st.s.generation = s.generation := by sorry

theorem Pending.settings {st : Stepping} {task : String} {by_ : Core.Withdrawal}
    (h : Pending s e A task by_ st) : st.s.attests = s.attests ∧ st.s.lingers = s.lingers := by sorry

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
    OkIn s e F st := by sorry

/-- A pending stepping in a step that later stops or enters its task again by its word. -/
theorem Pending.okIn {st : Stepping} {task : String} {by_ : Core.Withdrawal} {F : List Effect}
    (h : Pending s e A task by_ st) (hF : ∀ g ∈ st.effects, g ∈ F) (hc : TaskWithdrawnBy s e F task by_) :
    OkIn s e F st := by sorry

/-- `Pending` of a stepping whose `Ok` fields are `x`'s and whose task list is `x`'s. -/
theorem pending_update {s : State} {e : Event} {A : List Applied} {task : String} {by_ : Core.Withdrawal}
    {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {implementer : String} {movedAt : Core.Time}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {planRoles : List String} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool}
    {at' : Core.Time}
    (h : Pending s e A task by_ x) :
    Pending s e A task by_ ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests,
      evidence, told, x.s.pullRequest, implementer, movedAt, x.s.tasks, runs, rows, x.s.applied, x.s.owed, lastEffect,
      planRoles, outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting,
      linked, closeHeld, entries, x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand⟩, x.effects, at'⟩ := by sorry

/-- Each start moot of a stepping `Ok` from `a`: a held start of `a` named by `P`, whose word the event
gives. -/
theorem Ok.startMoots {a b : Stepping} {P : Core.Moot → Prop} (h : Ok s e A a) (hm : StartMoots a b P)
    (hP : ∀ f, f.kind = EffectMoot → P f.moot → StartMootOK s e b.effects f) : Ok s e A b := by sorry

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
  if pred == some `_root_.ProgressLine.Workflow.MergeEntered || pred == some `_root_.ProgressLine.Workflow.StandsIn || pred == some `_root_.ProgressLine.Workflow.MovesOn ||
      pred == some `_root_.ProgressLine.Workflow.ReturnsTo || pred == some `_root_.ProgressLine.Workflow.InputsReturn || pred == some `_root_.ProgressLine.Workflow.SettlesAt ||
      pred == some `_root_.ProgressLine.Workflow.SettleOK then
    throwError "ok_step: an entry goal is the caller's: {tgt}"
  -- A rewrite or an `apply` that fails is tried only where the goal names the function it is about: where
  -- it does not, it fails only after unfolding every task of the goal, about a second each time.
  let names (c : Name) (x : Expr) : Bool := (x.find? (·.isConstOf c)).isSome
  let hasF := names ``Workflow.forgetRunningAgent tgt
  let hasM := names ``Workflow.mootAgentTask tgt
  let hasMo := names ``Workflow.mootOwed tgt
  let hasL := names ``Workflow.leftFrom tgt
  let rwF ← `(tactic| rw [forgetRunningAgent_tasks])
  let rwM ← `(tactic| rw [mootAgentTask_tasks])
  let rwMo ← `(tactic| rw [C5Reach.mootOwed_tasks])
  let rwL ← `(tactic| rw [Rows.leftFrom_tasks])
  if pred == some ``_root_.ProgressLine.Workflow.C5Frames.LinesFrom then
    firstOf ([← `(tactic| exact Ok.lines (by assumption)), ← `(tactic| apply C5Frames.lines_putTask)] ++
      (if hasF then [rwF] else []) ++ (if hasM then [rwM] else []) ++ (if hasMo then [rwMo] else []) ++
      (if hasL then [rwL] else []))
    return
  if pred == some ``_root_.ProgressLine.Workflow.C5Frames.RoleNamed then
    evalTactic (← `(tactic| apply C5Frames.role_named))
    return
  if pred == some ``_root_.ProgressLine.Workflow.C5Frames.Linked then
    let u := tgt.appArg!
    let forIn ← `(tactic| apply C5Frames.linked_forIn)
    firstOf ([← `(tactic| assumption),
        ← `(tactic| exact C5Frames.linked_getD (Ok.lines (by assumption)) _),
        ← `(tactic| exact C5Frames.linked_of_fields (C5Frames.linked_getD (Ok.lines (by assumption)) _) rfl rfl),
        ← `(tactic| exact C5Frames.linked_of_fields (by assumption) rfl rfl)] ++
      (if names ``ForIn.forIn u then [forIn] else []) ++
      (if hasF then [rwF] else []) ++ (if hasMo then [rwMo] else []) ++ (if hasL then [rwL] else []) ++
      [← `(tactic| split)])
    return
  if pred == some ``And then
    evalTactic (← `(tactic| first | exact ⟨trivial, trivial⟩ | exact ⟨rfl, rfl⟩))
    return
  if pred == some ``Eq then
    evalTactic (← `(tactic| rfl))
    return
  let x := tgt.appArg!.consumeMData
  if pred == some ``_root_.ProgressLine.Workflow.Pending then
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
  unless pred == some ``_root_.ProgressLine.Workflow.Ok || pred == some ``_root_.ProgressLine.Workflow.OkP ||
      pred == some ``_root_.ProgressLine.Workflow.OkStep || pred == some ``_root_.ProgressLine.Workflow.OkStepM ||
      pred == some ``_root_.ProgressLine.Workflow.OptOk || pred == some ``_root_.ProgressLine.Workflow.OptOkStep do
    throwError "ok_step: not an Ok frame goal: {tgt}"
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptOk then
    evalTactic (← `(tactic| first | exact optOk_none | apply optOk_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OkStepM then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | apply okStepM_done_var; assumption | apply okStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | apply okStepM_yield_var; assumption | apply okStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.OptOkStep then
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
      if pred == some ``_root_.ProgressLine.Workflow.Ok then `(tactic| first | apply ok_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.OkP then `(tactic| first | apply okP_ite | split)
      else if pred == some ``_root_.ProgressLine.Workflow.OkStep then `(tactic| first | apply okStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.OkP then `(tactic| first | apply okP_bind | apply okP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.OkStep then `(tactic| apply okStep_bind)
        else `(tactic| first | apply ok_bind | apply ok_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| apply ok_forIn)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply ok_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.OkP then `(tactic| apply okP_run) else `(tactic| apply ok_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.OkStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply okStep_yield)
          | _ => `(tactic| apply okStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.OkP then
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
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Ok c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "ok_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply ok_update)
      else if c == ``Workflow.owe then `(tactic| (refine ok_owe ?_ ?_ rfl; rotate_left; first | exact Or.inl rfl | exact Or.inr rfl))
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Ok c.componentsRev.head!.toString)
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
    if mid.isAppOfArity ``Workflow.Stepping.mk 3 then
      let effects := mid.getArg! 1
      let pre? := match effects with
        | .proj ``Workflow.Stepping 1 z => some z
        | .app (.const ``Workflow.Stepping.effects _) z => some z
        | _ => none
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

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hb : StartInv s e b`: a held start whose agent is
free ends `started` at an event that can start it (`hstart`), and its task is held or entered at the
start's place. -/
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
    have hplace := invalidAgentWait_at h3'
    obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hfound
    dsimp only [Id.run, ForInStep.value]
    have hlink : C5Frames.Linked s { b.1.s.tasks.getD (taskIndex b.1.s.tasks
        (b.1.s.agentWaiters.getD b.2 default).task).1 default with wait := "" } :=
      C5Frames.linked_of_fields (C5Frames.linked_getD hb.lines _) rfl rfl
    have hstw : StartsAt s e w'.episode
        (agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) := hst
    have hXw : ∀ (f : Effect) (i : Nat), ∀ x ∈ (removeAgentWait (emit b.1 f).2 i).s.agentWaiters,
        x ∈ s.agentWaiters := fun _ _ x hx =>
      hbw x ((List.mem_append.mp hx).elim List.mem_of_mem_take List.mem_of_mem_drop)
    split
    all_goals rename_i b' heq
    all_goals split at heq
    all_goals cases heq
    · refine ⟨Ok.rememberHeldRetroAgent (Ok.holdsStart ?_ hlink), ?_⟩
      · exact ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
          (C5Frames.lines_putTask hb.lines hlink)
      intro x hx
      rw [rememberHeldRetroAgent_agentWaiters, holdsStart_agentWaiters] at hx
      exact hXw _ _ x hx
    · rename_i hf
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
          show ((b.1.s.tasks.set _ _).getD _ default).id = _ ∧ ((b.1.s.tasks.set _ _).getD _ default).line = _ ∧
            ((b.1.s.tasks.set _ _).getD _ default).«at» = _
          rw [C5Frames.getD_set_self hlt]
          exact ⟨rfl, rfl, rfl⟩)
      constructor
      · try dsimp only
        refine Ok.enterReady (Ok.holdsStart ?_ hlink) ?_ ?_ ?_
        · exact ok_update (Ok.removeAgentWait (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩))
            (C5Frames.lines_putTask hb.lines hlink)
        · exact C5Frames.linked_getD (Ok.holdsStart (ok_update (Ok.removeAgentWait
            (ok_startClose hb rfl ⟨rfl, rfl, w', hn', hstw⟩)) (C5Frames.lines_putTask hb.lines hlink)) hlink).lines _
        · simp only [stepAt, hl, ha]
        · unfold MergeEntered
          intro _
          rw [hi, ha]
          dsimp only
          rw [hid, hplace]
          refine Or.inr (Or.inr (Or.inl ⟨?_, _, hwin, hep, rfl, rfl⟩))
          rcases hst with ⟨hk, -⟩ | ⟨hk, hp, -⟩
          · exact Or.inl hk
          · exact Or.inr ⟨hk, hp⟩
      · intro x hx
        try dsimp only at hx
        rw [enterReady_agentWaiters, holdsStart_agentWaiters] at hx
        exact hXw _ _ x hx))

theorem Ok.tellPullRequestAtAnotherHead {s : State} {e : Event} {A : List Applied} {st : Stepping} {t : Task}
    {c : String} {pr : PullRequest} (h : Ok s e A st) : Ok s e A (tellPullRequestAtAnotherHead st t c pr) := by sorry

theorem Ok.tellInputHead {s : State} {e : Event} {A : List Applied} {st : Stepping} {input source verdict head : String}
    (h : Ok s e A st) : Ok s e A (tellInputHead st input source verdict head) := by sorry

theorem Ok.queueAttestationRead {st : Stepping} {s' : State} {t : Task} (h : Ok s e A st) :
    Ok s e A (queueAttestationRead st s' t) := by sorry

theorem Ok.keepAttestations {st : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : Ok s e A st) :
    Ok s e A (keepAttestations st ti r kept) := by sorry

theorem Ok.tellLateReview {st : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row} (h : Ok s e A st) :
    Ok s e A (tellLateReview st ti entry c row) := by sorry

theorem Ok.mergerCompleted {st : Stepping} {r : Report} {entry : Run} (h : Ok s e A st) :
    Ok s e A (mergerCompleted st r entry) := by sorry

theorem Ok.holdRetro {st : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice} (h : Ok s e A st)
    (ht : C5Frames.Linked s t) : Ok s e A (holdRetro st ti t hold n) := by sorry

theorem Ok.awaitChildren {st : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (awaitChildren st ti t mb c n) := by sorry

theorem Ok.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ok s e A st)
    (ht : C5Frames.Linked s t) : Ok s e A (holdsStart st t mb c n).2 := by sorry

theorem Ok.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Ok s e A st) :
    Ok s e A (tellStuckMergeState st t row r) := by sorry

theorem Ok.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ok s e A st) : Ok s e A (tellReviewerOnce st t row other kind words) := by sorry

theorem Ok.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Ok s e A st) :
    Ok s e A (openRound st ti w) := by sorry

theorem Ok.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Ok s e A st) :
    Ok s e A (stuckRound st t row before r) := by sorry

theorem Ok.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ok s e A st) :
    Ok s e A (tellRejection st t row other) := by sorry

theorem Ok.approveAttestation {st : Stepping} {t : Task} {row : Row} (h : Ok s e A st) :
    Ok s e A (approveAttestation st t row).2 := by sorry

theorem Ok.rejectedAttestation {st : Stepping} {t : Task} {row : Row} (h : Ok s e A st) :
    Ok s e A (rejectedAttestation st t row).2 := by sorry

theorem Ok.finishPass {st : Stepping} (h : Ok s e A st) : Ok s e A (finishPass st) := by sorry

theorem Ok.finishRounds {st : Stepping} : ∀ {n : Nat}, Ok s e A st → Ok s e A (finishRounds n st)
  := by sorry

theorem Ok.finishAttested {st : Stepping} (h : Ok s e A st) : Ok s e A (finishAttested st) := by sorry

theorem Ok.mergeAttested {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (mergeAttested st ti).2 := by sorry

attribute [local irreducible] finishAttested mergeAttested

/-! ## Withdrawals and the effect that answers for them -/

/-- What answers for the moot of `o` by `by_`: an effect of `tail`, or, no longer wanted, the move of `o`'s task off
`o`'s place (`LeaveCause`). -/
def Answered (s : State) (e : Event) (by_ : Core.Withdrawal) (tail : List Effect) (o : Owed) : Prop :=
  by_ = Core.EntrySuperseded ∧
      ((∃ g ∈ tail, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧ g.owe.task = o.task ∧
          g.owe.place = o.place ∧ g.owe.role = o.role ∧ MergeEntered s e o.task o.place ∧
          C5Frames.RoleNamed s o.task o.place o.role ∨
        g.kind = EffectJoin ∧ g.join.task = o.task ∧ C5Frames.JoinedByEvent s e o.task) ∨
        MergeTakeCause s tail o ∧ MergeEntered s e o.task o.place ∨
        MergeBaseCause s e o ∧ MergeEntered s e o.task o.place ∨
        AttestWaitCause s e o) ∨
    by_ = Core.RunEnd ∧ RunEnded e tail o ∨
    by_ = Core.NoLongerWanted ∧ LeaveCause s e o

theorem paired_of_moots {st : Stepping} {by_ : Core.Withdrawal} {L : Core.EffectID} {l : List Owed} {tail : List Effect}
    (h : Paired s tail) : Paired s (emitted (mootOf st.s.issue by_) L l ++ tail) := by sorry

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
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) : Ok s e A st' := by sorry

/-- `ok_of_block_in` from an `Ok` stepping, for a tail that closes and moots nothing. -/
theorem ok_of_block {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    (h : Ok s e A st) (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hk : ∀ f ∈ tail, f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation := by ok_gen)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers := by ok_set) : Ok s e A st' := by sorry

/-- `ok_of_block` from a pending stepping whose task the block stops or enters again by its word. -/
theorem ok_of_pending {st st' : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} {tail : List Effect}
    {task : String} {word : Core.Withdrawal}
    (h : Pending s e A task word st) (hcause : TaskWithdrawnBy s e tail task word)
    (hi : st'.s.issue = s.issue) (ho : st'.s.owner = s.owner) (ha : st'.s.applied = A)
    (heff : st'.effects = st.effects ++ (emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m) ++ tail))
    (howed : ∀ o ∈ st'.s.owed, o ∈ st.s.owed ∨ OwedBy tail o) (hp : Paired s tail)
    (hk : ∀ f ∈ tail, f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot)
    (hw : ∀ o ∈ st.s.owed, m o = true → Answered s e by_ tail o)
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) : Ok s e A st' := by sorry

/-- The attestation wait of `t` at its place: the owed tasks of its place and role are withdrawn, at an event that
runs the attestation passes (`AttestWaitCause`). -/
theorem ok_moot_attestWait {st : Stepping} {t : Task} {m : Owed → Bool} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hev : MergeEntered s e t.id (t.«at» + 1))
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) :
    Ok s e A (mootOwed st m Core.EntrySuperseded) := by sorry

/-- `waitAttestation` at an event that runs the attestation passes: the attestation wait's withdrawal, the task's
occupant forgotten, and the task waiting. -/
theorem Ok.waitAttestation {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (waitAttestation st ti) := by sorry

/-- The task the merge's gate reads stays the task the pass recorded: the same id and place. -/
theorem gate_entered {st : Stepping} {ti : Nat} {x : Task}
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1))
    (hxid : x.id = (st.s.tasks.getD ti default).id) (hxat : x.«at» = (st.s.tasks.getD ti default).«at») :
    MergeEntered s e
      ((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).id
      (((mergeAttested { st with s.tasks := putTask st.s.tasks ti x } ti).2.s.tasks.getD ti default).«at» + 1) := by sorry

set_option maxHeartbeats 1000000 in
theorem Ok.passAttested {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (passAttested st ti).2 := by sorry

theorem mem_put {α : Type} [Inhabited α] {l : List α} {v x : α} {cmp : α → α → Ordering}
    (h : x ∈ put l v cmp) : x ∈ l ∨ x = v := by sorry

/-- An entry whose agent is busy: the owed tasks of its place and role are withdrawn, the task's other
held starts are withdrawn, and `await_agent` holds its start, with its `Open`. `q` is the withdrawal's stepping,
or one that keeps every field `Ok` reads of it (`AwaitAgent` forgets the task's running agent between them);
`hent` is the event's entry of the task at its place, which the withdrawal's cause names. -/
theorem ok_moot_waitAgent {st q : Stepping} {m : Owed → Bool} {t : Task} {step : LineStep} {start : Owe}
    {since : Core.Time} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = step.role)
    (hent : MergeEntered s e t.id t.«at») (hrole : C5Frames.RoleNamed s t.id t.«at» step.role)
    (hq : Keeps (mootOwed st m Core.EntrySuperseded) q) :
    Ok s e A (waitAgent q t step start since) := by sorry

/-- An owe of a task's place and role withdraws what that task owes there, where the event enters it there
(`hent`). -/
theorem ok_moot_owe {st : Stepping} {m : Owed → Bool} {ow : Owe} (h : Pending s e A ow.task Core.EntrySuperseded st)
    (hm : ∀ o, m o = true → o.task = ow.task ∧ o.place = ow.place ∧ o.role = ow.role) (hr : ow.resent = false)
    (hent : MergeEntered s e ow.task ow.place) (hrole : C5Frames.RoleNamed s ow.task ow.place ow.role) :
    Ok s e A (owe (mootOwed st m Core.EntrySuperseded) EffectOweTask ow) := by sorry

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
    Ok s e A (owe mid EffectOweTask ow) := by sorry

theorem ok_moot_mergeBase {st : Stepping} {t : Task} {m : Owed → Bool}
    (h : Pending s e A t.id Core.EntrySuperseded st) (ht : C5Frames.Linked s t)
    (hphase : (stepAt t t.«at»).1.phase = Merging)
    (hstate : st.s.pullRequest.state = PullRequestMerged)
    (hbase : st.s.pullRequest.mergedIntoIssueBase = true)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role)
    (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (mootOwed st m Core.EntrySuperseded) := by sorry

/-- The place after a place is another place, including at Int64's wraparound. -/
theorem int64_add_one_ne (x : Int64) : x + 1 ≠ x := by sorry

/-- The withdrawal of the place a task leaves: each task it moots there is moved to another place by the event. -/
theorem ok_moot_left {st : Stepping} {id : String} {p : Int64} (h : Ok s e A st)
    (hleft : C5Frames.DistinctTasks s → ∃ q, q ≠ p ∧ C5Frames.EnteredByEvent s e id q) :
    Ok s e A (mootOwed st (fun o => o.task == id && o.place == p) Core.NoLongerWanted) := by sorry

/-- A return's leaving of its place keeps `Ok` when the event enters the task at another place. -/
theorem Ok.leftFrom {st : Stepping} {t : Task} {d : Int64} (h : Ok s e A st)
    (hleft : d ≠ t.«at» → C5Frames.DistinctTasks s → ∃ q, q ≠ t.«at» ∧ C5Frames.EnteredByEvent s e t.id q) :
    Ok s e A (leftFrom st t d) := by sorry

/-- A take-merge at a merging step `line` of `t`'s place withdraws what `t` owes there for that step's role, where the
event enters `t` there (`hent`). -/
theorem ok_moot_takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String}
    {ended : Notice} {m : Owed → Bool} (h : Pending s e A t.id Core.EntrySuperseded st) (ht : C5Frames.Linked s t)
    (hline : (stepAt t t.«at»).1 = line) (hphase : line.phase = Merging)
    (hm : ∀ o, m o = true → o.task = t.id ∧ o.place = t.«at» ∧ o.role = line.role)
    (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (takeMerge (mootOwed st m Core.EntrySuperseded) t line claim ended) := by sorry

theorem id_pure {α : Type} (x : α) : (pure x : Id α) = x := by sorry

theorem id_run {α : Type} (x : Id α) : Id.run x = x := by sorry

/-- A rejoin's round reset writes only rows and linked pull requests. -/
theorem clearRejoinedRound_line (st : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    clearRejoinedRound st t place step =
      { st with
        s.rows := st.s.rows.map (fun row =>
          if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row else row),
        s.linked := if step.role == Reviewer then withoutLinkedDecisions st.s.linked else st.s.linked } := by sorry

/-- Waiting for a verifying changes only the task's wait. -/
theorem Ok.waitVerifying {st : Stepping} {ti : Nat} (h : Ok s e A st) : Ok s e A (waitVerifying st ti) := by sorry

/-- The settle pass's rejoin of a task that implements nothing, at an event that runs that pass with attestation on
(`hev`, `ha`, `hl`): its join answers for the task's withdrawn owed work. -/
theorem Ok.rejoinAttester {st : Stepping} {ti : Nat} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle) (ha : s.attests = true)
    (hl : s.lingers = false) : Ok s e A (rejoinAttester st ti) := by sorry

/-! ## The failed input an `owe_task` carries -/

/-- An effect without the failed input its `owe_task` may carry: what C5 reads of it. -/
def strip (f : Effect) : Effect := { f with owe.failed := default }

theorem paired_strip (s : State) : ∀ l : List Effect, Paired s (l.map strip) ↔ Paired s l
  := by sorry

theorem mem_strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {g : Effect} (hg : g ∈ l) :
    ∃ g' ∈ l', strip g' = strip g := by sorry

theorem OwedBy.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {o : Owed} (h : OwedBy l o) :
    OwedBy l' o := by sorry

theorem HeldIn.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {w : AgentWaiter} (h : HeldIn l w) :
    HeldIn l' w := by sorry

theorem NamesStart.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {ep : Core.EffectID} {sub : String}
    {w : AgentWaiter} (h : NamesStart s l ep sub w) : NamesStart s l' ep sub w := by sorry

theorem EnteredAgain.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {task : String}
    (h : EnteredAgain s e l task) : EnteredAgain s e l' task := by sorry

theorem TaskWithdrawnBy.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {task : String}
    {by_ : Core.Withdrawal} (h : TaskWithdrawnBy s e l task by_) : TaskWithdrawnBy s e l' task by_ := by sorry

theorem StartWithdrawn.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {w : AgentWaiter}
    {by_ : Core.Withdrawal} (h : StartWithdrawn s e l w by_) : StartWithdrawn s e l' w by_ := by sorry

theorem CloseOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : CloseOK s e l f) :
    CloseOK s e l' f := by sorry

theorem MootOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : MootOK s e l f) :
    MootOK s e l' f := by sorry

theorem map_set_getD_idem {α : Type} [Inhabited α] (f : α → α) (hf : ∀ x, f (f x) = f x) :
    ∀ (l : List α) (i : Nat), (l.map f).set i (f (l.getD i default)) = l.map f
  := by sorry

theorem oweFailedFrom_strip (effs : List Effect) («from» : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effs «from» id why).map strip = effs.map strip := by sorry

/-- A stepping whose effects are `x`'s up to `strip` is `Ok` where `x` is. -/
theorem ok_of_strip {x : Stepping} {l : List Effect} (h : Ok s e A x) (hm : x.effects.map strip = l.map strip) :
    Ok s e A { x with effects := l } := by sorry

theorem ok_oweFailedFrom {x : Stepping} {«from» : Nat} {id : String} {why : FailedInput} (h : Ok s e A x) :
    Ok s e A { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

theorem Ok.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (takeMerge st t line claim n) := by sorry

theorem holdsStart_agentWaiters (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.s.agentWaiters = st.s.agentWaiters := by sorry

theorem rememberHeldRetroAgent_agentWaiters (st : Stepping) (task : String) :
    (rememberHeldRetroAgent st task).s.agentWaiters = st.s.agentWaiters := by sorry

/-- An entry from an agent wait holds no start and withdraws none. -/
theorem enterReady_agentWaiters (st : Stepping) (t : Task) (step : LineStep) (claim reason : String) (mb : Bool)
    (c : Handoff) (n : Notice) (failed : FailedInput) :
    (enterReady st t step claim mb c reason n true failed).s.agentWaiters = st.s.agentWaiters := by sorry

set_option maxHeartbeats 2000000 in
theorem Ok.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {movedBack fromAgent : Bool}
    {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hstep : step = (stepAt t t.«at»).1) (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (enterReady st t step claim movedBack carried reason ended fromAgent failed) := by sorry

/-- `t` stands at `j` of `st`'s tasks, whose ids are distinct: the task `enter` finds again after a
`holdsStart` that holds nothing is `t`'s id at `t`'s place. -/
theorem holdsStart_reload {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {j : Nat}
    (hti : taskIndex st.s.tasks t.id = (j, true)) (hjt : st.s.tasks.getD j default = t)
    (hf : (holdsStart st t mb c n).1 = false) :
    ((holdsStart st t mb c n).2.s.tasks.getD (taskIndex (holdsStart st t mb c n).2.s.tasks t.id).1 default).id =
        t.id ∧
      ((holdsStart st t mb c n).2.s.tasks.getD (taskIndex (holdsStart st t mb c n).2.s.tasks t.id).1 default).«at» =
        t.«at» := by sorry

/-- `t` stands in `st` at the first index of its id: the task `enter` finds again. -/
def StandsIn (s : State) (st : Stepping) (t : Task) : Prop :=
  C5Frames.DistinctTasks s → ∃ j, taskIndex st.s.tasks t.id = (j, true) ∧ st.s.tasks.getD j default = t

/-- A task written at the first index of its id stands there. -/
theorem stands_put {l : List Task} {i : Nat} {x : Task} (hti : taskIndex l x.id = (i, true))
    (hid : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = (i, true) ∧ (l.set i x).getD i default = x := by sorry

set_option maxHeartbeats 2000000 in
theorem Ok.enter {st : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String} {ended : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) (hent : MergeEntered s e t.id t.«at») (hpos : StandsIn s st t) :
    Ok s e A (enter st t movedBack carried reason ended) := by sorry

/-- The task at `ti` of `st` moves on, by the event, to the place after its own: an entry of the event. -/
def MovesOn (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)

/-- The index a task's id finds is still its own once the list's ids are kept. -/
theorem index_kept {l l' : List Task} {i : Nat} (hids : l'.map (·.id) = l.map (·.id))
    (hti : taskIndex l (l.getD i default).id = (i, true)) : taskIndex l' (l'.getD i default).id = (i, true) := by sorry

theorem index_lt {l : List Task} {i : Nat} {id : String} (hti : taskIndex l id = (i, true)) : i < l.length := by sorry

theorem Ok.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ok s e A st)
    (hmv : MovesOn s e st ti) : Ok s e A (moveOn st ti c n w) := by sorry

/-- The task at the index an id finds is found by its own id, at that index. -/
theorem taskIndex_self {l : List Task} {id : String} (hl : (taskIndex l id).1 < l.length) :
    taskIndex l (l.getD (taskIndex l id).1 default).id = ((taskIndex l id).1, true) := by sorry

/-- A return of failed inputs, in a taken report's step: the inputs it returns enter where the rule
returns them. -/
def InputsReturn (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s → e.kind = EventReport ∧ Taken s e.report ∧ st.s.attests = s.attests

/-- An input `returnAttested` enters, or a task a `Settle` returns (`returnLacking`), stands where the rule returns it.
-/
theorem input_entered {input : Task} (hrep : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle)
    (ha : s.attests = true) (hl : C5Frames.Linked s input) (h0 : lastImplementation input ≠ 0) :
    C5Frames.EnteredByEvent s e input.id (lastImplementation input) := by sorry

/-- A task written at the first index of its id, which it keeps, stands there. -/
theorem stands_put' {l : List Task} {i : Nat} {x : Task} (hti : taskIndex l (l.getD i default).id = (i, true))
    (hid : (l.getD i default).id = x.id) :
    taskIndex (l.set i x) x.id = (i, true) ∧ (l.set i x).getD i default = x := by sorry

/-- The return's search for the start it owed changes only that start's failure. -/
theorem Ok.markAgentWait {q : Stepping} {from_ : Nat} {id : String} {why : FailedInput} (h : Ok s e A q) :
    Ok s e A (markAgentWait q from_ id why) := by sorry

/-- One failed input's return, its guard known: the input enters at its last implementation. -/
theorem Ok.returnInputStep {p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : Ok s e A p) (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle) ∧ s.attests = true) :
    Ok s e A (returnInputStep p t row carried id) := by sorry

/-- The settle's return of a task to its last implementation, which it has: the task enters there. -/
theorem Ok.returnMoved {p : Stepping} {id : String} {why : FailedInput} (h : Ok s e A p)
    (h0 : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0)
    (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle) ∧ s.attests = true) :
    Ok s e A (returnMoved p id why) := by sorry

/-- A `Settle`'s last pass: each task it returns enters at its last implementation (`InputReturnEntry`), and each task
it rejoins (LEGION's decision of 2026-12-17 08:05Z) is rejoined as the attestation settle rejoins a task. -/
theorem Ok.returnLacking {st : Stepping} (h : Ok s e A st) (he : e.kind = EventSettle) :
    Ok s e A (returnLacking st) := by sorry

theorem Ok.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ok s e A st)
    (hin : InputsReturn s e st)
    (hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
    Ok s e A (returnAttested st ti c).2 := by sorry

/-- The task at `ti` of `st` returns, by the event, to the place a fail returns it to (`returnPlace`); the event
would also move it on from its place (where an attester's failed inputs return, it waits there for its attestation). -/
def ReturnsTo (s : State) (e : Event) (st : Stepping) (ti : Nat) (rt : Int64) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ Taken s e.report ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) rt) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)

theorem returnAttested_false {st : Stepping} {ti : Nat} {c : Handoff}
    (h : (returnAttested st ti c).1 = false) : (returnAttested st ti c).2 = st := by sorry

theorem Ok.returnWork {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hrt : ReturnsTo s e st ti rt) :
    Ok s e A (returnWork st ti rt c reason n w) := by sorry

/-- The task at `ti` of `st` settles its review round by the event: it moves on, or returns where it
returns to by default. -/
def SettlesAt (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ Taken s e.report ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) 0)

theorem Ok.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hset : SettlesAt s e st ti) :
    Ok s e A (settleRound st ti row before at' c n w) := by sorry

/-- The review of the task at `ti` of `st` enters again, by the event, at the task's own place: an entry of the event
(R13's stale-pass rerun, LEGION 2026-12-18 08:34Z). -/
def ReentersAgain (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»

set_option maxHeartbeats 2000000 in
theorem Ok.reenterReview {st : Stepping} {ti : Nat} (h : Ok s e A st) (hre : ReentersAgain s e st ti) :
    Ok s e A (reenterReview st ti) := by sorry

/-- Each task the settle can move on is, by the event, to enter the place after its own, and each review it can enter
again is to enter its own place: the tasks that run and wait for their attestation, on a plan that attests and does
not linger. -/
def SettleOK (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s → (st.s.tasks.map (·.id)).Nodup ∧
    (st.s.attests = true → st.s.lingers = false → ∀ T ∈ st.s.tasks, T.state = TaskRunning →
      T.wait = WaitAttestation → C5Frames.EnteredByEvent s e T.id (T.«at» + 1) ∧
        C5Frames.EnteredByEvent s e T.id T.«at»)

set_option maxHeartbeats 1000000 in
theorem Ok.settlePass {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle) :
    Ok s e A (settlePass st) := by sorry

/-- A pass of the settle keeps `SettleOK`: each task it leaves running and waiting for its attestation is one its
input held so (`SettleWaits.waits_pass`), so a later pass moves on only a task the settle's input could. -/
theorem SettleOK.pass {st : Stepping} (h : SettleOK s e st) : SettleOK s e (settlePass st) := by sorry

/-- The rerun of the done attesters keeps `SettleOK`: it rejoins only done tasks, so each task it leaves running and
waiting for its attestation is its input's. -/
theorem SettleOK.rerun {st : Stepping} (h : SettleOK s e st) : SettleOK s e (rerunDone st) := by sorry

/-- The rerun of the done attesters keeps `Ok`: each rejoin does. -/
theorem Ok.rerun {st : Stepping} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle) : Ok s e A (rerunDone st) := by sorry

/-- The settle, its pass repeated until a pass changes nothing, keeps `Ok`: each pass, the rerun then `settlePass`,
does. -/
theorem Ok.settleAttestations {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle) :
    Ok s e A (settleAttestations st) := by sorry

/-! ## The reports and their outputs -/

theorem report_cases (s : State) (r : Report) :
    InvalidReturnTo r ∨ NoRun s r ∨ StaleAttempt s r ∨
      (Serves s r ∧
        (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed)) ∨
      AnotherAuthor s r ∨
      (OfTheWorker s r ∧ supersedingEntry s.owed (Case.task s r).id (Case.place s r) r.role
        (Case.entry s r).entry > (Case.entry s r).entry) ∨
      StaleEntryAhead s r ∨ StaleEntryBehind s r ∨ (Judged s r ∧ RefusedLater s r) ∨
      Taken s r := by sorry

/-! ## The effects of every step -/

theorem ok_init (t : Core.Time) (he : e.kind = EventReport) : Ok s e s.applied { s, effects := [], «at» := t } := by sorry

theorem ok_initPull (t : Core.Time) (he : e.kind = EventPullRequest) (ho : e.pullRequest.own = true) :
    Ok s e s.applied { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := t } := by sorry

theorem ok_spend {st : Stepping} {r : Report} (h : Ok s e A st) :
    Ok s e (putApplied st.s.applied { key := r.key, report := r.body }) (spend st r) := by sorry

theorem good_refuse {st : Stepping} {status : Int64} {code w : String} (h : Ok s e A st) :
    Good s e (refuse st status code w).2 := by sorry

theorem good_refuseSpent {st : Stepping} {r : Report} {code w : String} (h : Ok s e A st) :
    Good s e (refuseSpent st r code w).2 := by sorry

theorem good_refShape {t : Core.Time} {r : Report} {out : State × List Effect} (he : e.kind = EventReport) (h : RefShape s t r out) :
    Good s e out.2 := by sorry

theorem paired_closes {issue outcome : String} {L : Core.EffectID} {l : List Owed} :
    Paired s (emitted (closeOf issue outcome) L l) := by sorry

theorem ok_takenWith {t : Core.Time} {row : Row} (hT : Taken s e.report) (he : e.kind = EventReport) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) (takenWith s t e.report row) := by sorry

theorem Pre.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (he : e.kind = EventReport)
    (h : C5Reach.Pre s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by sorry

theorem returnTarget_congr {a b : Task} (h1 : a.line = b.line) (h2 : a.«at» = b.«at») :
    returnTarget a = returnTarget b := by sorry

/-- The report's own task in a stepping the report reaches before it moves a task: at the first index of
its id, with the input's id, place and line. -/
theorem pre_src {t : Core.Time} {P : Stepping} (hT : Taken s e.report) (hp : C5Reach.Pre s t e.report P)
    (hd : C5Frames.DistinctTasks s) :
    taskIndex P.s.tasks (P.s.tasks.getD (Case.index s e.report) default).id = (Case.index s e.report, true) ∧
    (P.s.tasks.getD (Case.index s e.report) default).id = (Case.task s e.report).id ∧
    (P.s.tasks.getD (Case.index s e.report) default).«at» = (Case.task s e.report).«at» ∧
    (P.s.tasks.getD (Case.index s e.report) default).line = (Case.task s e.report).line := by sorry

theorem ReachAt.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (he : e.kind = EventReport)
    (h : C5Reach.ReachAt s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by sorry

theorem good_servesNoRun {t : Core.Time} {T : Task} {r : Report} (he : e.kind = EventReport) :
    Good s e (servesNoRun { s, effects := [], «at» := t } T r).2 := by sorry

/-- A taken report's output: its report path's stepping, settled, `Ok`. -/
theorem taken_ok (hT : Taken s e.report) (he : e.kind = EventReport) :
    ∃ st, report s e.«at» e.report = ((settleAttestations st).s, (settleAttestations st).effects) ∧
      Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) (settleAttestations st) := by sorry

theorem report_good (he : e.kind = EventReport) : Good s e (report s e.«at» e.report).2 := by sorry

/-- A pull request event moves the task it reaches to the place after its own. -/
theorem movesOn_pull (he : e.kind = EventPullRequest) (hown : e.pullRequest.own = true)
    (hf : (taskIndex s.tasks e.pullRequest.task).2 = true) (st : Stepping) (ht : st.s.tasks = s.tasks) :
    MovesOn s e st (taskIndex s.tasks e.pullRequest.task).1 := by sorry

/-- `openMergeRun` finds an open run of the task's merger at the task's place, in the generation. -/
theorem openMergeRun_some {st : State} {t : Task} {r : OpenRun} (h : openMergeRun st t = some r) :
    r ∈ st.openRuns ∧ r.task = t.id ∧ r.place = t.«at» ∧ r.role = Merger ∧ r.generation = st.generation := by sorry

/-- Where `openMergeRun` finds none, no open run is the task's merger's at its place in the generation. -/
theorem openMergeRun_none {st : State} {t : Task} (h : openMergeRun st t = none) :
    ∀ r ∈ st.openRuns, ¬ (r.task = t.id ∧ r.place = t.«at» ∧ r.role = Merger ∧ r.generation = st.generation) := by sorry

/-- A running task that stands in merging stands at a merge step. -/
theorem phase_of_standing {t : Task} (hs : standing t = Merging) (hr : t.state = TaskRunning) :
    (stepAt t t.«at»).1.phase = Merging := by sorry

/-! ## The held starts' events -/

theorem ok_initAt (t : Core.Time) (he : e.kind ≠ EventPullRequest) :
    Ok s e s.applied { s, effects := [], «at» := t } := by sorry

theorem invalidAgentWait_congr {s1 s2 : State} (hg : s1.generation = s2.generation) (ht : s1.tasks = s2.tasks)
    (ho : s1.ownArchitect = s2.ownArchitect) (w : AgentWaiter) : invalidAgentWait s1 w = invalidAgentWait s2 w := by sorry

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
            KeepsWaitAt t w.place ∧ ¬ WantsWait s t w ∧ by_ = Core.NoLongerWanted))) := by sorry

/-- A held start withdrawn by a moot that names it and the event that withdraws it. -/
theorem Ok.mootAgentWait {st : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : Ok s e A st)
    (hc : ∃ w, NamesStart s st.effects (st.s.agentWaiters.getD i default).episode
      (agentWaitSubject st.s.issue (st.s.agentWaiters.getD i default)) w ∧ StartWithdrawn s e st.effects w by_) :
    Ok s e A (mootAgentWait st i by_) := by sorry

theorem ok_startClose {st : Stepping} {f : Effect} (h : Ok s e A st) (hk : f.kind = EffectClose)
    (hc : StartCloseOK s e st.effects f) : Ok s e A (emit st f).2 := by sorry

/-- What the reconciling pass of `agentAvailable` keeps: an `Ok` stepping that holds only the input's
held starts, with the input's tasks and own architect. -/
def ReconcileInv (s : State) (e : Event) (b : Stepping × Nat) : Prop :=
  Ok s e s.applied b.1 ∧ (∀ w ∈ b.1.s.agentWaiters, w ∈ s.agentWaiters) ∧ b.1.s.tasks = s.tasks ∧
    b.1.s.ownArchitect = s.ownArchitect

theorem id_bind {α β : Type} (x : Id α) (f : α → Id β) : x >>= f = f x := by sorry

theorem invalidAgentWait_found {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (taskIndex s.tasks w.task).2 = true := by sorry

/-- A wait `invalidAgentWait` keeps stands at its task's place. -/
theorem invalidAgentWait_at {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place := by sorry

/-- `holdsStart` that holds nothing keeps the id, line and place of the task at `t`'s index. -/
theorem holdsStart_task {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti)
    (hat : (st.s.tasks.getD ti default).id = t.id ∧ (st.s.tasks.getD ti default).line = t.line ∧
      (st.s.tasks.getD ti default).«at» = t.«at»)
    (hf : (holdsStart st t mb c n).1 = false) :
    ((holdsStart st t mb c n).2.s.tasks.getD ti default).id = t.id ∧
      ((holdsStart st t mb c n).2.s.tasks.getD ti default).line = t.line ∧
      ((holdsStart st t mb c n).2.s.tasks.getD ti default).«at» = t.«at» := by sorry

/-- What the starting pass of `agentAvailable` keeps: an `Ok` stepping that holds only the input's held
starts. -/
def StartInv (s : State) (e : Event) (b : Stepping × Nat) : Prop :=
  Ok s e s.applied b.1 ∧ ∀ w ∈ b.1.s.agentWaiters, w ∈ s.agentWaiters

/-- `agentAvailable` moots each stale held start by its word at an agent-available fact (`hrec`), and
closes an open held start only where its event can start it (`hpt`). -/
theorem good_agentAvailable {at_ : Core.Time} {generation : Int64} {point : Option WorkPoint}
    (he : e.kind ≠ EventPullRequest)
    (hrec : point = none → generation = s.generation →
      e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation)
    (hpt : generation = s.generation → ∀ episode subject, episode ≠ 0 →
      point.any (fun p => p.episode != episode || p.subject != subject) = false → StartsAt s e episode subject) :
    Good s e (agentAvailable s at_ generation point).2 := by sorry

/-! ## The settles and the hand-off of a busy agent's start -/

/-- A task with no line stands in no step. -/
theorem stepAt_nil {t : Task} {p : Int64} (h : t.line = []) : (stepAt t p).2 = false := by sorry

/-- A predicate every pass of a loop over a range keeps holds of what the loop hands back. -/
theorem forIn_range_inv {β : Type} (P : β → Prop) {n : Nat} {init : β} {f : Nat → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ i b, P b → P (Id.run (f i b)).value) : P (Id.run (forIn [:n] init f)) := by sorry

/-- The `end_step` a settle emits for a run it ends, `stopped`. -/
def runEnd (r : OpenRun) : Effect :=
  { (default : Effect) with
    kind := EffectEndStep
    step := { (default : StepRecord) with
      task := r.task, place := r.place, role := r.role, claim := r.claim, entry := r.entry,
      result := ResultStopped, generation := r.generation } }

/-- A settle's end of one run, or rule 2's end of a merger's run at its task's own pull request merged into another
issue's branch: each task still owed for it withdrawn as run end, then its `end_step`. -/
theorem ok_endRun {st : Stepping} {r : OpenRun} (h : Ok s e A st)
    (he : (e.kind = EventSettle ∨ e.kind = EventSettleStart) ∨
      e.kind = EventPullRequest ∧ e.pullRequest.own = true ∧ e.pullRequest.pullRequest.state = PullRequestMerged ∧
        e.pullRequest.pullRequest.mergedIntoIssueBase = true ∧ r.role = Merger) (hr : r.entry > 0) :
    Ok s e A (emit (mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd)
      (runEnd r)).2 := by sorry

theorem ok_setOpenRuns {x : Stepping} {l : List OpenRun} (h : Ok s e A x) :
    Ok s e A { x with s.openRuns := l } := by sorry

/-- A settle's run-end pass: each run it finds over ends, with the tasks still owed for it withdrawn as run
end. -/
theorem Ok.endOverRuns {st : Stepping} {starting : Option StartPlace} (h : Ok s e A st)
    (he : e.kind = EventSettle ∨ e.kind = EventSettleStart) : Ok s e A (endOverRuns st starting) := by sorry

/-- Rule 2 at a task's merge (`atMergePull`): the end of the open merge run where the task's own pull request merged
into another issue's branch (a run end, `ok_endRun`), the merger's tell where it opened beside that run, and the
merger's start (`Ok.enter`) where it opened with no merger run open, the task running at its merge with no wait. -/
theorem Ok.atMergePull {t : Core.Time} (he : e.kind = EventPullRequest) (hown : e.pullRequest.own = true)
    (hf : (taskIndex s.tasks e.pullRequest.task).2 = true)
    (hS : standing (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) = Merging) :
    Ok s e s.applied (atMergePull { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := t }
      (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) e.pullRequest.pullRequest) := by sorry

set_option maxHeartbeats 1000000 in
theorem good_pullRequestEvent {t : Core.Time} (he : e.kind = EventPullRequest) :
    Good s e (pullRequestEvent s t e.pullRequest).2 := by sorry

theorem endOverRuns_tasks (st : Stepping) (starting : Option StartPlace) :
    (endOverRuns st starting).s.tasks = st.s.tasks := by sorry

/-- A `SettleStart`'s effects: its run-end pass from the input state. -/
theorem good_settleStart {t : Core.Time} {p : StartPlace} (he : e.kind = EventSettleStart) :
    Good s e (settleStart s t p).2 := by sorry

/-- A loop with an early return whose every pass returns nothing or `v` returns nothing or `v`. -/
theorem forIn_none_or {α β γ : Type} (l : List α) (b0 : β) (v : γ)
    (f : α → Option γ × β → Id (ForInStep (Option γ × β)))
    (hf : ∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some v) :
    (Id.run (forIn l ((none : Option γ), b0) f)).1 = none ∨ (Id.run (forIn l ((none : Option γ), b0) f)).1 = some v := by sorry

/-- An `AwaitAgent`'s effects: nothing where the start it hands over is not its task's step there or a valid held
start of it stands; else the tasks owed there withdrawn and the start held, with its `Open` (`ok_moot_waitAgent`),
entered by the event (`C5Frames.AwaitEntry`). -/
set_option maxHeartbeats 1000000 in
theorem good_awaitAgent {t : Core.Time} (he : e.kind = EventAwaitAgent) :
    Good s e (awaitAgent s t e.agentStart).2 := by sorry

/-- A loop with an early return of `v`, whose every pass from a state of nothing hands on nothing or returns `v`,
returns `v` where one of its elements `a0` always returns it. -/
theorem forIn_some {α β γ : Type} (v : γ) (f : α → Option γ × β → Id (ForInStep (Option γ × β))) (a0 : α)
    (hf : ∀ a b, (∃ b', f a (none, b) = ForInStep.yield (none, b')) ∨ (∃ b', f a (none, b) = ForInStep.done (some v, b')))
    (hfire : ∀ b, ∃ b', f a0 (none, b) = ForInStep.done (some v, b')) :
    ∀ (l : List α) (b0 : β), a0 ∈ l → (Id.run (forIn l ((none : Option γ), b0) f)).1 = some v
  := by sorry

/-- The effects a busy agent's wait appends: the task's earlier held starts' moots, its `await_agent` and one `Open`,
of a start, for the issue's architect, with the start bound. -/
theorem waitAgent_opens (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    ∃ l, (waitAgent q t step start since).effects = q.effects ++ l ∧
      (l.filter (·.kind == EffectOpen)).length = 1 ∧
      ∀ f ∈ l, f.kind = EffectOpen →
        f.open.kind = "start" ∧ f.open.owner = q.s.owner ∧ f.open.workLimit = Core.StartBound := by sorry

/-- The `Open`s of an `AwaitAgent`'s hand-off of a start: one, a start's, for the issue's architect, with the start
bound. -/
theorem awaitAgent_main_opens (s : State) (at_ : Core.Time) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (m : Owed → Bool) :
    ((waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t step
        start since).effects.filter (·.kind == EffectOpen)).length ≤ 1 ∧
      ∀ f ∈ (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t
        step start since).effects, f.kind = EffectOpen →
        f.open.kind = "start" ∧ f.open.owner = s.owner ∧ f.open.workLimit = Core.StartBound := by sorry

/-- A `Settle`'s release of the tasks held for their children: each is held again by a hold that still holds it, or
runs again and is entered where it stands, an entry of the event (`C5Frames.ReleaseEntry`). -/
theorem Ok.releaseHeldRetro {st : Stepping} (h : Ok s e A st) (he : e.kind = EventSettle)
    (hids : C5Frames.DistinctTasks s → st.s.tasks.map (·.id) = s.tasks.map (·.id)) :
    Ok s e A (releaseHeldRetro st) := by sorry

/-- A `Settle`'s joins made again: each a quiet `join`, its task's join no longer unqueued. -/
theorem Ok.joinCarried {st : Stepping} (h : Ok s e A st) : Ok s e A (joinCarried st) := by sorry

/-- Releasing waits for a verifying preserves `Ok`. -/
theorem Ok.releaseVerifying {st : Stepping} (h : Ok s e A st) : Ok s e A (releaseVerifying st) := by sorry

/-- A `Settle`'s effects: the attestations settle, the runs over end, the held tasks are released, the joins
made again, and the tasks whose own head's read lacks an input return (`doc.go`, "A Settle at time t"). -/
theorem good_settle {t : Core.Time} (he : e.kind = EventSettle) : Good s e (settle s t).2 := by sorry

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

theorem RunEndSoFar.refl (p : Option StartPlace) (st0 : Stepping) : RunEndSoFar p st0 st0 := by sorry

theorem RunEndSoFar.endRun {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b) :
    RunEndSoFar p st0 (emit (mootOwed b (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry)
      Core.RunEnd) (runEnd r)).2 := by sorry

theorem RunEndSoFar.endRunNoEntry {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b)
    (hr : ¬ r.entry > 0) : RunEndSoFar p st0 (emit b (runEnd r)).2 := by sorry

/-- The end of the run a start at `p` runs again at its own entry: its `end_step` alone, every owed task kept. -/
theorem RunEndSoFar.restart {p : Option StartPlace} {st0 b : Stepping} {r : OpenRun} (h : RunEndSoFar p st0 b)
    (hr : restartsEntry p r = true) : RunEndSoFar p st0 (emit b (runEnd r)).2 := by sorry

/-- C5 at a run's end, on the pass (`doc.go`, "A Settle at time t", its second pass, and "A SettleStart at time
t"): the run-end pass appends only step moots by run end and `stopped` `end_step`s, owes nothing new, and after it no
owed task is owed for a run it ended (its task, role and an entry above 0), but for the run a start runs again at its
own entry, whose owed task the new run carries (`Rerun`). By the input rule, that task, role and entry name the run
alone (`C5Frames.RunEntryNamesRun`). -/
theorem endOverRuns_pass (st : Stepping) (p : Option StartPlace) : RunEndSoFar p st (endOverRuns st p) := by sorry

/-- The effects of every step of the copy: each `Open` right after its trigger, each `Close` at its
outcome, each `Moot` at its withdrawal. -/
theorem step_good (s : State) (e : Event) : Good s e (step s e).2 := by sorry

/-! ## Keys -/

theorem appliedOf_cons (a : Applied) (l : List Applied) (k : String) :
    appliedOf (a :: l) k = if (a.key == k) = true then (a, true) else appliedOf l k := by sorry

theorem appliedOf_absent : ∀ {l : List Applied} {k : String}, (appliedOf l k).2 = false → ∀ a ∈ l, a.key ≠ k
  := by sorry

theorem appliedOf_append_absent : ∀ (l1 l2 : List Applied) (k : String), (∀ a ∈ l1, a.key ≠ k) →
    appliedOf (l1 ++ l2) k = appliedOf l2 k
  := by sorry

theorem appliedOf_putApplied {l : List Applied} {k b : String} (h : (appliedOf l k).2 = false) :
    appliedOf (putApplied l { key := k, report := b }) k = ({ key := k, report := b }, true) := by sorry

theorem putApplied_ne {l : List Applied} {k b : String} (h : (appliedOf l k).2 = false) :
    putApplied l { key := k, report := b } ≠ l := by sorry

/-! ## Owed tasks -/

theorem owes_eq_any (claim : String) (run : Run) : ∀ l : List Owed,
    owes l claim run = l.any (fun o => o.claim == claim && o.task == run.task && o.place == run.place &&
      o.entry == run.entry)
  := by sorry

/-! ## The statements -/

/-- C5 (a) over a step function. -/
def OpenOnce (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event),
    let effs := (stepFn s e).2
    (∀ (i : Nat) (hi : i < effs.length) (o : Core.Open), expects s effs[i] = some o →
      ∃ g, effs[i + 1]? = some g ∧ g.kind = EffectOpen ∧ g.open = o) ∧
    (∀ (i : Nat) (hi : i < effs.length), effs[i].kind = EffectOpen →
      ∃ (j : Nat) (hj : j < effs.length) (o : Core.Open), j + 1 = i ∧ expects s effs[j] = some o ∧
        effs[i].open = o)

def ResendOpensNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), let effs := (stepFn s e).2
    ∀ (i : Nat) (hi : i < effs.length),
      (effs[i].kind = EffectOweTask ∨ effs[i].kind = EffectOweEntry) → effs[i].owe.resent = true →
      (hnext : i + 1 < effs.length) → effs[i + 1].kind ≠ EffectOpen

/-- C5 (b) over a step function. A start's `Close` names a start open in the input or held earlier in
the step. -/
def CloseOnlyAtOutcome (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectClose → CloseOK s e (stepFn s e).2 f

/-- The events at which a rule of the copy withdraws an obligation (doc.go, "Rules of Step"); a delivery, a restart
and any other work point withdraw nothing. -/
def Withdrawing (e : Event) : Prop :=
  e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventAgentAvailable ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∨ e.kind = EventAwaitAgent ∨ e.kind = EventSettle ∨
    e.kind = EventSettleStart

/--
C5 (c) over a step function. A `Moot` occurs only at a `Withdrawing` event, never at a delivery, a
restart or the work point of a delivery or notice.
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

/--
C5 (d) for a restart (R7, "a restart included"): it changes nothing and emits nothing, so it closes
and withdraws nothing.
-/
def RestartChangesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventRestart → stepFn s e = (s, [])

/-- C5 (a) for a report the step refuses without spending its key: sent again, it opens nothing. -/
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
    step s e = settleStart s e.«at» e.starting := by sorry

theorem step_awaitAgent_eq {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    step s e = awaitAgent s e.«at» e.agentStart := by sorry

/-- The `Open`s an `AwaitAgent` emits: at most one. A free agent's start opens its step obligation through the
entry (`Rows.opens_enterReady`), a busy one the start obligation of its wait (`awaitAgent_main_opens`), and a
hand-off the guard refuses opens none. -/
theorem await_agent_opens_at_most_one {s : State} {e : Event} (he : e.kind = EventAwaitAgent) :
    ((step s e).2.filter (·.kind == EffectOpen)).length ≤ 1 := by sorry

/-- C5 for a start found busy again: nothing changes. -/
theorem await_agent_held_changes_nothing : AwaitAgentHeldChangesNothing step := by sorry

/-- C5 for a settle before a start: only run-end effects. -/
theorem settle_start_only_ends : SettleStartOnlyEnds step := by sorry

/-- C5 at a run's end for a settle before a start: nothing stays owed for a run it ended. -/
theorem settle_start_leaves_nothing_owed : SettleStartLeavesNothingOwed step := by sorry

theorem step_report_eq {s : State} {e : Event} (he : e.kind = EventReport) : step s e = report s e.«at» e.report := by sorry

theorem taken_applied {s : State} {e : Event} (hT : Taken s e.report) (he : e.kind = EventReport) :
    (report s e.«at» e.report).1.applied = putApplied s.applied { key := e.report.key, report := e.report.body } := by sorry

/--
C5 (a): each non-resent `owe_task` or `owe_entry` effect is followed at once by one `Open` of kind `step` of the
owed run's subject, episode the owe's id, owner the issue's architect, work limit `DeliverBound`; the
`stop` of a task stops is followed at once by one `Open` of kind `notice` of `<issue>/<task>`, episode
the stop's id, `NoticeBound`; every `Open` is so preceded.
-/
theorem open_once : OpenOnce step := by sorry

/-- C5 at an `AwaitAgent`: at most one `Open`, the wait's start obligation or the owed start's step obligation. -/
theorem await_agent_opens_one_start : AwaitAgentOpensOneStart step := by sorry

theorem resend_opens_nothing : ResendOpensNothing step := by sorry

/--
C5 (b): a `Close` is emitted only for an owed task in `s.owed`, with outcome `delivered` only on a
delivered event naming its effect, and `advanced` only on a taken report of that task's run.
-/
theorem close_only_at_outcome : CloseOnlyAtOutcome step := by sorry

/-- The workflow core moots a step obligation or a held start, never a notice. -/
theorem workflow_moot_kind (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) : f.moot.kind = ObligationStep ∨ f.moot.kind = "start" := by sorry

/-- A step obligation is mooted as entry superseded or run end, or, no longer wanted, only where the event moves the
owed task off its place (`LeaveCause`, LEGION's decision of 2026-12-19 04:37:14Z); a held start by a withdrawal word. -/
theorem workflow_moot_reason (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) :
    (f.moot.kind = ObligationStep → f.moot.by_ = Core.EntrySuperseded ∨ f.moot.by_ = Core.RunEnd ∨
      f.moot.by_ = Core.NoLongerWanted ∧ ∃ o, (o ∈ s.owed ∨ OwedBy (step s e).2 o) ∧
        f.moot.subject = subjectOf s.issue o.task o.place o.role o.entry ∧ f.moot.episode = o.effect ∧
        LeaveCause s e o) ∧
      (f.moot.kind = "start" → StartWithdrawalWord f.moot.by_) := by sorry

theorem step_rest {s : State} {e : Event} (h1 : e.kind ≠ EventReport) (h2 : e.kind ≠ EventDelivered)
    (h3 : e.kind ≠ EventPullRequest) (h4 : e.kind ≠ EventAgentAvailable)
    (h7 : e.kind ≠ EventAwaitAgent) (h8 : e.kind ≠ EventSettle) (h9 : e.kind ≠ EventSettleStart)
    (h6 : ¬ (e.kind = EventWorkPoint ∧ e.point.kind = "start")) : step s e = (s, []) := by sorry

/--
C5 (c): a `Moot` comes only at a `Withdrawing` event. A step obligation's moot names a task owed
before the step or in it, by `entry superseded` where the step owes that task's place and role again or holds its
start, asks it to rejoin, takes its merge, or enters a merge place after the pull request merged into its issue
base; or by `run end` where a settle ends its run. A held start's
moot names a start open in the input or held earlier in the step, withdrawn by its event: an agent-available fact
that finds it stale, or a new entry of its task.
-/
theorem moot_only_at_withdrawal : MootOnlyAtWithdrawal step := by sorry

/--
C5 (d): the work point of a step's delivery or of a notice changes nothing and emits nothing; the work
point of a held start closes only that start, `started`.
-/
theorem work_point_closes_nothing : WorkPointClosesNothing step := by sorry

/-- C5 (d) for a restart: it changes nothing and emits nothing, so it withdraws no owed task. -/
theorem restart_changes_nothing : RestartChangesNothing step := by sorry

/-! ### A report refused unspent, sent again -/

theorem noOpen_refuse {s : State} {t : Core.Time} {status : Int64} {code w : String} :
    ∀ f ∈ (refuse { s, effects := [], «at» := t } status code w).2, f.kind ≠ EffectOpen := by sorry

theorem noOpen_refuse_resend {s : State} {t : Core.Time} {o : Owe} {status : Int64} {code w : String} :
    ∀ f ∈ (refuse (emit { s, effects := [], «at» := t }
      { (default : Effect) with kind := EffectOweEntry, owe := o }).2 status code w).2, f.kind ≠ EffectOpen := by sorry

theorem noOpen_refuseSpent {st : Stepping} {r : Report} {code w : String} (h : ∀ f ∈ st.effects, f.kind ≠ EffectOpen) :
    ∀ f ∈ (refuseSpent st r code w).2, f.kind ≠ EffectOpen := by sorry

theorem noOpen_refShape {s : State} {t : Core.Time} {r : Report} {out : State × List Effect} (h : RefShape s t r out) :
    ∀ f ∈ out.2, f.kind ≠ EffectOpen := by sorry

theorem servesNoRun_shape {s : State} {t : Core.Time} {T : Task} {r : Report} :
    servesNoRun { s, effects := [], «at» := t } T r = (s, []) ∨
      ∃ code w, servesNoRun { s, effects := [], «at» := t } T r = refuse { s, effects := [], «at» := t } 409 code w := by sorry

theorem spent_ne {s : State} {r : Report} {code w : String} (hA : (appliedOf s.applied r.key).2 = false) {t : Core.Time} :
    (refuseSpent { s, effects := [], «at» := t } r code w).1.applied ≠ s.applied := by sorry

/-- `s'` is `s` but for its effect counter and its owed tasks, which no rule that refuses a report reads: a
refusal's output state, whose predicates the proof below reads through these lemmas rather than by unfolding
the refusal against `s`. -/
def SameBut (s s' : State) : Prop := s' = { s with lastEffect := s'.lastEffect, owed := s'.owed }

theorem NoRun.same {s s' : State} {r : Report} (hs : SameBut s s') (h : NoRun s r) : NoRun s' r := by sorry

theorem AnotherAuthor.same {s s' : State} {r : Report} (hs : SameBut s s') (h : AnotherAuthor s r) :
    AnotherAuthor s' r := by sorry

theorem StaleEntryAhead.same {s s' : State} {r : Report} (hs : SameBut s s') (h : StaleEntryAhead s r) :
    StaleEntryAhead s' r := by sorry

theorem StaleEntryBehind.same {s s' : State} {r : Report} (hs : SameBut s s') (h : StaleEntryBehind s r) :
    StaleEntryBehind s' r := by sorry

theorem Judged.same {s s' : State} {r : Report} (hs : SameBut s s') (h : Judged s r) : Judged s' r := by sorry

theorem RefusedLater.same {s s' : State} {r : Report} (hs : SameBut s s') (h : RefusedLater s r) :
    RefusedLater s' r := by sorry

theorem Case.entry_same {s s' : State} {r : Report} (hs : SameBut s s') : Case.entry s' r = Case.entry s r := by sorry

theorem owes_entry_same {s s' : State} {r : Report} {c : String} (hs : SameBut s s')
    (h : owes s'.owed c (Case.entry s r) = true) : owes s'.owed c (Case.entry s' r) = true := by sorry

theorem runsFreeAt_same {s s' : State} {r : Report} (hs : SameBut s s') :
    runsFreeAt s'.tasks (Case.entry s' r).task (Case.entry s' r).place =
      runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place := by sorry

/-- C5 (a) for a report refused without spending its key: the same report sent again opens nothing. -/
theorem refused_again_opens_nothing : RefusedAgainOpensNothing step := by sorry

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
      id := "a", «at» := 1, state := TaskRunning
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

/-- The step-moot contract before it included a task leaving its place. -/
def OldStepMootOK (s : State) (e : Event) (effs : List Effect) (f : Effect) : Prop :=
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
        AttestWaitCause s e o) ∨
     f.moot.by_ = Core.RunEnd ∧ RunEnded e effs o)

/-- Leaving place 3 withdraws its owed task, which the old step-moot contract did not permit. -/
theorem leftFrom_refutes_old_step_moot :
    let s := owing (at_ 3) (owedAt 3 Tester "t")
    let st : Stepping := { s, effects := [], «at» := 0 }
    let out := leftFrom st (s.tasks.getD 0 default) 2
    let f := out.effects.getD 0 default
    f ∈ out.effects ∧ f.kind = EffectMoot ∧ f.moot.by_ = Core.NoLongerWanted ∧
      ¬ OldStepMootOK s (default : Event) out.effects f := by sorry

theorem merged_with_owed_counterexample :
    ((mergedWithOwed.tasks.getD 0 default).line.all
      (fun line => line.phase != Merging || !line.implements)) = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectMoot = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectTakeMerge = true ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectOweTask = false ∧
    (kinds (step mergedWithOwed (NewReport 200 planner)).2).contains EffectJoin = false := by sorry

theorem merge_take_cause_coverage :
    MergeTakeCause mergedWithOwed (step mergedWithOwed (NewReport 200 planner)).2 (owedAt 2 Merger "m") := by sorry

theorem merge_base_cause_coverage :
    MergeBaseCause PullRequestMergeWitness.mergedIntoBase PullRequestMergeWitness.plannerReport
      (owedAt 2 Merger "m") := by sorry

def OldMootOnlyAtWithdrawal (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), ∀ f ∈ (stepFn s e).2, f.kind = EffectMoot →
    (e.kind = EventReport ∨ e.kind = EventPullRequest) ∧
    ∃ o, (o ∈ s.owed ∨ OwedBy (stepFn s e).2 o) ∧
      f.moot = { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                 episode := o.effect, by_ := f.moot.by_ } ∧
      (f.moot.by_ = Core.EntrySuperseded ∧
        (∃ g ∈ (stepFn s e).2, g.kind = EffectOweTask ∧ g.owe.task = o.task ∧ g.owe.place = o.place ∧ g.owe.role = o.role ∨
          g.kind = EffectJoin ∧ g.join.task = o.task))

theorem merged_with_owed_refutes_old_moot_contract : ¬ OldMootOnlyAtWithdrawal step := by sorry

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
    Taken (at_ 1) planner := by sorry

theorem resend_opens_nothing_coverage :
    let first := step reentered (NewReport 200 staleTester)
    let second := step first.1 (NewReport 200 staleTester)
    first.1.owed = second.1.owed ∧
    (second.2.getD 0 default).owe.resent = true ∧
    kinds second.2 = [EffectOweEntry, EffectRefuse] := by sorry

/-- A delivered event closes its owed task `delivered`, and a taken report closes its run's `advanced`. -/
theorem close_only_at_outcome_coverage :
    (step (owing (at_ 2) (owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Delivered) ∧
    (step (owing (at_ 1) (owedAt 1 Planner "p")) (NewReport 200 planner)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Advanced) := by sorry

/--
A return to a step withdraws the task owed there by `Core.EntrySuperseded`, and a settle's run end
withdraws the task owed for the run by `Core.RunEnd`. No step withdraws by `Core.TaskStopped` any
more (`NoStop`).
-/
theorem moot_only_at_withdrawal_coverage :
    (step (owing (at_ 3) (owedAt 2 Implementer "i")) (NewReport 200 (by_ Tester "t" 1 "{}" VerdictFail))).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded) ∧
    (step overRun (NewSettle 300)).2.any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) := by sorry

/--
A restart occurs while a task is owed: the step must leave the owed task, and the acceptance's
faulted step (`Faults/RestartMoots.lean`) withdraws it.
-/
theorem restart_changes_nothing_coverage :
    (NewRestart 300).kind = EventRestart ∧
    (owing (at_ 2) (owedAt 2 Implementer "i")).owed.any (fun o => o.effect == 9) ∧
    (step (owing (at_ 2) (owedAt 2 Implementer "i")) (NewRestart 300)).1.owed ≠ [] := by sorry

/-- A work point names an owed task's episode while that task is owed. -/
theorem work_point_closes_nothing_coverage :
    (NewWorkPoint 300 ObligationStep (subjectOf "L-7" "a" 2 Implementer 1) 9).kind = EventWorkPoint ∧
    (owing (at_ 2) (owedAt 2 Implementer "i")).owed.any (fun o => o.effect == 9) := by sorry

/-- An entry whose agent is busy holds its start: `await_agent`, then at once its `Open` of kind `start`. -/
theorem start_open_coverage :
    (kinds (step busy (NewReport 200 planner)).2).take 2 = [EffectAwaitAgent, EffectOpen] ∧
    expects busy ((step busy (NewReport 200 planner)).2.getD 0 default) =
      some ((step busy (NewReport 200 planner)).2.getD 1 default).open := by sorry

/-- Once the agent is free, an agent-available fact of the generation, or the start's work point,
closes the held start `started`. -/
theorem start_close_coverage :
    (step freed (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) ∧
    (step freed startPoint).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 1 &&
        f.close.outcome == Core.Started) := by sorry

/-- An agent-available fact of the generation that finds a held start stale moots it by its word: task `a` gone from
`waiting`, its start (episode 1) is mooted `task_withdrawn`. -/
theorem start_moot_coverage :
    (step { waiting with tasks := waiting.tasks.filter (·.id != "a") } (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 1 &&
        f.moot.by_ == Core.TaskWithdrawn) := by sorry

/-- C5 (d) as stated before the port: every work point changes nothing. -/
def OldWorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → stepFn s e = (s, [])

/-- The held start's work point, once its agent is free, closes the start and owes its task. -/
theorem start_point_refutes_old_work_point_contract : ¬ OldWorkPointClosesNothing step := by sorry

/-- An `AwaitAgent` whose agent is busy holds the start it is handed: one `await_agent` and exactly one `Open`, a
start's. -/
theorem await_agent_coverage :
    (kinds (step busyAt2 (NewAwaitAgent 300 implStart)).2) = [EffectAwaitAgent, EffectOpen] ∧
    ((step busyAt2 (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 := by sorry

/-- An `AwaitAgent` whose agent is free owes the start at once: one `owe_task` from the agent's wait and exactly
one `Open`, its step obligation, with no wait left behind. -/
theorem await_agent_free_coverage :
    (kinds (step (at_ 2) (NewAwaitAgent 300 implStart)).2) = [EffectOweTask, EffectOpen] ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.getD 0 default).owe.fromAgentWait = true ∧
    (step (at_ 2) (NewAwaitAgent 300 implStart)).1.agentWaiters = [] := by sorry

/-- The same start handed over again while task `a` holds it: nothing changes. -/
theorem await_agent_again_coverage : step waiting heldAgain = (waiting, []) := by sorry

/-- A settle before a start ends a run of another generation, withdrawing as run end the task still owed for it,
and leaves nothing owed for it. -/
theorem run_end_coverage :
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectEndStep && f.step.result == ResultStopped &&
      f.step.entry == 1) ∧
    (step overRun startingElsewhere).1.owed = [] := by sorry

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/




end Workflow

end ProgressLine
