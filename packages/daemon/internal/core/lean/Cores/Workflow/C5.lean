import Cores.Workflow.C5Frames
import Cores.Workflow.C5Reach
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.PullRequestMergeWitness
import Cores.Workflow.Rows.InputsOf
import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.ProgressReportFrame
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
  a `Settle`, a `SettleStart` or a `testing` event). A `Moot` of kind `step` names a task owed before the step or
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
     f.close.outcome = Core.Advanced ∧ e.kind = EventReport ∧ Taken s e.report ∧ runMatch s e.report o = true ∨
     f.close.outcome = Core.Advanced ∧ e.kind = EventReport ∧
        ∃ fix, ConsumedRepair s e.report fix ∧
          (repairReportRefusal s (Case.task s e.report) fix e.report).1 = "" ∧
          repairOwedMatch (Case.task s e.report) fix o = true)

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
  if e.kind == EventPullRequest && s.ownsPullRequest e.pullRequest.pullRequest then e.pullRequest.pullRequest
  else s.pullRequest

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

/-- An ordinary move withdraws the owe of the place it leaves. `ci_fix.go:324-350` also withdraws the
matching merge owe when it returns the task to its first attester, without requiring a different place. -/
def LeaveCause (s : State) (e : Event) (o : Owed) : Prop :=
  (C5Frames.DistinctTasks s → ∃ p, p ≠ o.place ∧ C5Frames.EnteredByEvent s e o.task p) ∨
    (o ∈ s.owed ∧ e.kind = EventTesting ∧ e.testing.cause = CauseMergeReturn ∧
      ∃ p, C5Frames.CIMergeReturnEntry s e.testing.wait o.task o.place p)

/-- `o` is owed for a run a settle ends: an `end_step` of `o`'s task, role and entry, `stopped`, at a `Settle` or
a `SettleStart`, where `o`'s entry is above 0 (`doc.go`, "A Settle at time t": "each task Owed still holds for it
(its Task, Role and Entry, where Entry is above 0) is mooted as run end, then end_step names the run ... with
Result stopped"). Under the input rule `C5Frames.RunEntryNamesRun` that task, role and entry name one run. -/
def RunEnded (e : Event) (effs : List Effect) (o : Owed) : Prop :=
  (e.kind = EventSettle ∨ e.kind = EventSettleStart) ∧ 0 < o.entry ∧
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
  rcases h with h | ⟨word, hw, hg⟩
  · exact Or.inl h
  · exact Or.inr ⟨word, hw.mono hs, hg⟩

theorem StartWithdrawn.word {effs : List Effect} {w : AgentWaiter} {by_ : Core.Withdrawal}
    (h : StartWithdrawn s e effs w by_) : StartWithdrawalWord by_ := by
  unfold StartWithdrawalWord
  rcases h with ⟨-, -, h⟩ | ⟨word, hw, hg⟩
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

theorem MootOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l') (h : MootOK s e l f) :
    MootOK s e l' f := by
  rcases h with ⟨o, ho, hf, h⟩ | ⟨hk, w, hn, hw⟩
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
  · exact Or.inr ⟨hk, w, hn.mono hs, hw.mono hs⟩

theorem CloseOK.mono {s : State} {e : Event} {l l' : List Effect} {f : Effect} (hs : ∀ g ∈ l, g ∈ l')
    (h : CloseOK s e l f) : CloseOK s e l' f := by
  rcases h with h | ⟨hk, ho, w, hn, ha⟩
  · exact Or.inl h
  · exact Or.inr ⟨hk, ho, w, hn.mono hs, ha⟩

theorem MootOK.kind {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind = ObligationStep ∨ f.moot.kind = "start" := by
  rcases h with ⟨_, _, hm, _⟩ | hk
  · exact Or.inl (by rw [hm])
  · exact Or.inr hk.1

theorem MootOK.not_notice {s : State} {e : Event} {effs : List Effect} {f : Effect} (h : MootOK s e effs f) :
    f.moot.kind ≠ ObligationNotice := by
  rcases h.kind with hk | hk <;> rw [hk] <;> decide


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

theorem ok_update {s : State} {e : Event} {A : List Applied} {x : Stepping} {tree : String}
    {mergerOwed : Bool} {receipts : List MergerReceipt} {evidence : List Attestation}
    {told : List Told} {implementer : String} {movedAt : Core.Time} {tasks : List Task}
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {planRoles : List String} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {leavesCI : Bool} {tested : List TestedStates} {waitBounds : List TestingWait}
    {at' : Core.Time}
    (h : Ok s e A x) (hlines : C5Frames.LinesFrom s tasks) :
    Ok s e A ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests, evidence, told,
      x.s.pullRequest, implementer, movedAt, tasks, runs, rows, x.s.applied, x.s.owed, lastEffect, planRoles, outOfWorkflow,
      ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting, linked, closeHeld, entries,
      x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits, mergeCannotLand, leavesCI, tested,
      waitBounds⟩, x.effects, at'⟩ :=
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

theorem Keeps.refl (a : Stepping) : Keeps a a := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, WaitersFrom.refl _ _, ⟨rfl, rfl⟩⟩

theorem Keeps.trans {a b c : Stepping} (h1 : Keeps a b) (h2 : Keeps b c) : Keeps a c :=
  ⟨h2.issue.trans h1.issue, h2.owner.trans h1.owner, h2.applied.trans h1.applied, h2.owed.trans h1.owed,
   h2.tasks.trans h1.tasks, h2.pull.trans h1.pull, h2.effects.trans h1.effects, h2.generation.trans h1.generation,
   h1.waiters.trans h2.waiters, ⟨h2.settings.1.trans h1.settings.1, h2.settings.2.trans h1.settings.2⟩⟩

theorem Ok.keeps {a b : Stepping} (h : Ok s e A a) (hk : Keeps a b) : Ok s e A b := by
  refine ⟨hk.issue.trans h.issue, hk.owner.trans h.owner, hk.applied.trans h.applied, ?_, ?_, ?_,
    hk.pull.trans h.pull, fun w hw => ?_, hk.generation.trans h.generation,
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
    exact paired_cons_plain (by rw [hk]; decide) (expects_none (by rw [hk]; decide) (by rw [hk]; decide)) (paired_moots fun g hg => h g (List.mem_cons_of_mem _ hg))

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
  unfold mootAgentTask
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
  refine Or.inr ⟨by rw [hfm], w', ?_, ?_⟩
  · rw [hfm]
    simpa only [agentWaitSubject, startSubject, hi] using hn
  · rw [hfm]
    refine Or.inr ⟨by_, by rw [hs.2.1, hwt]; exact hc, ?_⟩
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
    st.s.pullRequest = EventPull s e := by
  obtain ⟨a, ha, hm⟩ := h
  exact hm.pull.trans ha.pull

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
    {runs : List Run} {rows : List Row} {lastEffect : Core.EffectID} {planRoles : List String} {outOfWorkflow : Bool}
    {ownArchitect : String} {childrenWait : ChildrenWait} {childrenWaitedAt : Core.Time}
    {openChildren : List OpenChild} {beneath : List String} {resting : List RestingRoot}
    {linked : List PullRequest} {closeHeld : Bool} {entries : List RoleEntry}
    {runningAgentsKnown : Bool} {runningAgents : List AgentOccupant} {openRuns : List OpenRun} {treeWaits : Bool}
    {mergeCannotLand : Bool} {leavesCI : Bool} {tested : List TestedStates} {waitBounds : List TestingWait}
    {at' : Core.Time}
    (h : Pending s e A task by_ x) :
    Pending s e A task by_ ⟨⟨x.s.issue, tree, x.s.generation, x.s.owner, x.s.lingers, mergerOwed, receipts, x.s.attests,
      evidence, told, x.s.pullRequest, implementer, movedAt, x.s.tasks, runs, rows, x.s.applied, x.s.owed, lastEffect,
      planRoles, outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting,
      linked, closeHeld, entries, x.s.agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand, leavesCI, tested, waitBounds⟩, x.effects, at'⟩ := by
  obtain ⟨a, ha, hm⟩ := h
  exact ⟨a, ha, hm.issue, hm.owner, hm.applied, hm.owed, hm.tasks, hm.pull, hm.generation, hm.waiters, hm.effects,
    hm.settings⟩

/-- Each start moot of a stepping `Ok` from `a`: a held start of `a` named by `P`, whose word the event
gives. -/
theorem Ok.startMoots {a b : Stepping} {P : Core.Moot → Prop} (h : Ok s e A a) (hm : StartMoots a b P)
    (hP : ∀ f, f.kind = EffectMoot → P f.moot → StartMootOK s e b.effects f) : Ok s e A b := by
  obtain ⟨l, hl, hk⟩ := hm.effects
  refine ⟨hm.issue.trans h.issue, hm.owner.trans h.owner, hm.applied.trans h.applied, ?_, ?_, ?_,
    hm.pull.trans h.pull, fun w hw => ?_, hm.generation.trans h.generation,
    ⟨hm.settings.1.trans h.settings.1, hm.settings.2.trans h.settings.2⟩⟩
  · rw [hl]
    refine good_append h.good (paired_moots fun f hf => (hk f hf).1) ?_ ?_
    · intro f hf hc
      exact absurd ((hk f hf).1.symm.trans hc) (by decide)
    · intro f hf _
      exact Or.inr (hl ▸ hP f (hk f hf).1 (hk f hf).2)
  · intro o ho
    rw [hm.owed] at ho
    rw [hl]
    exact (h.owed o ho).imp id OwedBy.mono
  · rw [hm.tasks]; exact h.lines
  · rw [hl]
    exact waiters_after h.waiters (WaitersFrom.of_sub hm.waiters) w hw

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
      pred == some `Workflow.SettleOK then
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
  let rwL ← `(tactic| rw [C5Reach.leftFrom_tasks])
  if pred == some ``Workflow.C5Frames.LinesFrom then
    firstOf ([← `(tactic| exact Ok.lines (by assumption)), ← `(tactic| apply C5Frames.lines_putTask)] ++
      (if hasF then [rwF] else []) ++ (if hasM then [rwM] else []) ++ (if hasMo then [rwMo] else []) ++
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
          let lemma := mkIdent (Name.str `Workflow.Ok c'.componentsRev.head!.toString)
          `(tactic| apply $lemma)
        | none => throwError "ok_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then `(tactic| apply ok_update)
      else if c == ``Workflow.owe then `(tactic| (refine ok_owe ?_ ?_ rfl; rotate_left; first | exact Or.inl rfl | exact Or.inr rfl))
      else do
        let lemma := mkIdent (Name.str `Workflow.Ok c.componentsRev.head!.toString)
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
    {c : String} {pr : PullRequest} (h : Ok s e A st) : Ok s e A (tellPullRequestAtAnotherHead st t c pr) := by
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
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (awaitChildren st ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' ok_step

theorem Ok.holdsStart {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : Ok s e A st)
    (ht : C5Frames.Linked s t) : Ok s e A (holdsStart st t mb c n).2 := by
  show OkP s e A _
  ok_unfold [Workflow.holdsStart]
  repeat' ok_step

theorem Ok.tellStuckMergeState {st : Stepping} {t : Task} {row : Row} {r : Round} (h : Ok s e A st) :
    Ok s e A (tellStuckMergeState st t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' ok_step
  all_goals split <;> simpa [emit] using h.lines

theorem Ok.tellReviewerOnce {st : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : Ok s e A st) : Ok s e A (tellReviewerOnce st t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' ok_step

theorem Ok.openRound {st : Stepping} {ti : Nat} {w : StepRecord} (h : Ok s e A st) :
    Ok s e A (openRound st ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' ok_step

theorem Ok.stuckRound {st : Stepping} {t : Task} {row : Row} {before r : Round} (h : Ok s e A st) :
    Ok s e A (stuckRound st t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' ok_step

theorem Ok.tellRejection {st : Stepping} {t : Task} {row : Row} {other : Nat} (h : Ok s e A st) :
    Ok s e A (tellRejection st t row other) := by
  unfold Workflow.tellRejection
  split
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
    (h : Paired s tail) : Paired s (emitted (mootOf st.s.issue by_) L l ++ tail) := by
  induction l generalizing L with
  | nil => exact h
  | cons o l ih =>
    simp only [emitted, List.cons_append]
    exact paired_cons_plain (by simp only [mootOf]; decide)
      (expects_none (by simp only [mootOf]; decide) (by simp only [mootOf]; decide)) ih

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
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation := by ok_gen)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers := by ok_set) : Ok s e A st' :=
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
    (hlines : C5Frames.LinesFrom s st'.s.tasks) (hpull : st'.s.pullRequest = EventPull s e)
    (hwait : WaitersFrom st.s.agentWaiters tail st'.s.agentWaiters)
    (hgen : st'.s.generation = s.generation)
    (hset : st'.s.attests = s.attests ∧ st'.s.lingers = s.lingers) : Ok s e A st' :=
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
    refine Or.inl ⟨rfl, Or.inr (Or.inr (Or.inr ⟨?_, ?_⟩))⟩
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
      X.line = (st.s.tasks.getD ti default).line → X.pullState = (st.s.tasks.getD ti default).pullState →
      X.pullMergedIntoIssueBase = (st.s.tasks.getD ti default).pullMergedIntoIssueBase →
      Ok s e A (Workflow.mergeAttested { st with s.tasks := putTask st.s.tasks ti X } j).2 := fun X j hid hl hps hpm =>
    Ok.mergeAttested (ok_update h (C5Frames.lines_putTask h.lines
      (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) hid hl hps hpm)))
  show OkP s e A _
  ok_unfold [Workflow.passAttested]
  repeat' ok_step
  all_goals first
    | (refine gate_entered hev ?_ ?_ <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))
    | (refine (hM _ _ ?_ ?_ ?_ ?_).lines <;>
        (first | rfl | (dsimp only; done) | (dsimp only; (repeat' split) <;> first | rfl | simp_all) | ((repeat' split) <;> first | rfl | simp_all)))
    | exact C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl
    | (refine C5Frames.linked_of_fields (C5Frames.linked_getD ?_ _) rfl rfl
       refine (hM _ _ ?_ ?_ ?_ ?_).lines <;>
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
    movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed }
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

/-- Withdraw the owes at a task/place where the event has authority to make them no longer wanted. -/
theorem ok_moot_place {st : Stepping} {id : String} {p : Int64} (h : Ok s e A st)
    (hcause : ∀ o ∈ st.s.owed, o.task = id → o.place = p → LeaveCause s e o) :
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
  · intro o ho hmo
    simp only [Bool.and_eq_true, beq_iff_eq] at hmo
    exact Or.inr (Or.inr ⟨rfl, hcause o ho hmo.1 hmo.2⟩)
  · simpa only [mootOwed_eq] using h.lines
  · simpa only [mootOwed_eq] using h.pull

/-- An ordinary move withdraws the existing owe as it leaves its place. -/
theorem ok_moot_left {st : Stepping} {id : String} {p : Int64} (h : Ok s e A st)
    (hleft : C5Frames.DistinctTasks s → ∃ q, q ≠ p ∧ C5Frames.EnteredByEvent s e id q) :
    Ok s e A (mootOwed st (fun o => o.task == id && o.place == p) Core.NoLongerWanted) :=
  ok_moot_place h fun o _ hi hp => Or.inl fun hd => by
    rw [hi, hp]
    exact hleft hd

/-- The CI command withdraws its merge entry's owes under the same guards that authorize its attester entry. -/
theorem ok_moot_mergeReturn {st : Stepping} {id : String} {p target : Int64} (h : Ok s e A st)
    (hsource : st.s.owed = s.owed)
    (he : e.kind = EventTesting) (hc : e.testing.cause = CauseMergeReturn)
    (hentry : C5Frames.CIMergeReturnEntry s e.testing.wait id p target) :
    Ok s e A (mootOwed st (fun o => o.task == id && o.place == p) Core.NoLongerWanted) :=
  ok_moot_place h fun o ho hi hp =>
    Or.inr ⟨by simpa only [hsource] using ho, he, hc, target, by rw [hi, hp]; exact hentry⟩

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
  · by_cases hn : ended.kind = "" <;> simp [takeMerge, tellEnded, emit_eq, mootOwed_eq, hn, h.pull]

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
(`hev`, `ha`, `hl`; a `testing` event runs it only where a decision moved a task): its join answers for the task's
withdrawn owed work. -/
theorem Ok.rejoinAttester {st : Stepping} {ti : Nat} {c : Bool} (h : Ok s e A st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨
      e.kind = EventTesting ∧ C5Frames.TestingMoved s e)
    (ha : s.attests = true) (hl : s.lingers = false) : Ok s e A (rejoinAttester st ti c) := by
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
      rcases C5Frames.linked_getD h.lines ti with ⟨hnil, -⟩ | ⟨original, ho, hid, hline, -, -⟩
      · exfalso
        have h2 := hg'.2
        generalize st.s.tasks.getD ti default = T at hnil h2
        unfold stepAt firstAttesting at h2
        simp [hnil] at h2
      · refine ⟨original, ho, hid, ?_, ?_⟩
        · unfold implements; rw [hline]; exact hg'.1
        · unfold stepAt firstAttesting; rw [hline]; exact hg'.2
    refine ok_of_block (m := fun o => o.task == (st.s.tasks.getD ti default).id) (by_ := Core.EntrySuperseded)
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
      exact C5Frames.lines_putTask h.lines (C5Frames.linked_of_fields (C5Frames.linked_getD h.lines ti) rfl rfl)

/-! ## The failed input an `owe_task` carries -/

/-- An effect without the failed input its `owe_task` may carry: what C5 reads of it. -/
def strip (f : Effect) : Effect := { f with owe.failed := default }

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
  rcases h with h | ⟨word, hw, hg⟩
  · exact Or.inl h
  · exact Or.inr ⟨word, hw.strip hm, hg⟩

theorem CloseOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : CloseOK s e l f) :
    CloseOK s e l' f := by
  rcases h with h | ⟨hk, ho, w, hn, ha⟩
  · exact Or.inl h
  · exact Or.inr ⟨hk, ho, w, hn.strip hm, ha⟩

theorem MootOK.strip {l l' : List Effect} (hm : l.map strip = l'.map strip) {f : Effect} (h : MootOK s e l f) :
    MootOK s e l' f := by
  rcases h with ⟨o, ho, hf, hw⟩ | ⟨hk, w, hn, hw⟩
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
  · exact Or.inr ⟨hk, w, hn.strip hm, hw.strip hm⟩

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

theorem Ok.takeMerge {st : Stepping} {t : Task} {line : LineStep} {claim : String} {n : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) : Ok s e A (takeMerge st t line claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' ok_step2

theorem holdsStart_agentWaiters (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.s.agentWaiters = st.s.agentWaiters := by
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
    (c : Handoff) (n : Notice) (failed : FailedInput) :
    (enterReady st t step claim mb c reason n true failed).s.agentWaiters = st.s.agentWaiters := by
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2,
    Workflow.enterReady, Workflow.takeMerge, Workflow.rememberRunningAgent, Bool.not_true, Bool.false_eq_true,
    ↓reduceIte, Id.run]
  repeat' (first | split | rfl | simp only [emit, tellEnded, owe_eq, mootOwed_eq])

set_option maxHeartbeats 2000000 in
theorem Ok.enterReady {st : Stepping} {t : Task} {step : LineStep} {claim reason : String} {movedBack fromAgent : Bool}
    {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : Ok s e A st) (ht : C5Frames.Linked s t)
    (hstep : step = (stepAt t t.«at»).1) (hent : MergeEntered s e t.id t.«at») :
    Ok s e A (enterReady st t step claim movedBack carried reason ended fromAgent failed) := by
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
theorem holdsStart_reload {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {j : Nat}
    (hti : taskIndex st.s.tasks t.id = (j, true)) (hjt : st.s.tasks.getD j default = t)
    (hf : (holdsStart st t mb c n).1 = false) :
    ((holdsStart st t mb c n).2.s.tasks.getD (taskIndex (holdsStart st t mb c n).2.s.tasks t.id).1 default).id =
        t.id ∧
      ((holdsStart st t mb c n).2.s.tasks.getD (taskIndex (holdsStart st t mb c n).2.s.tasks t.id).1 default).«at» =
        t.«at» := by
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

set_option maxHeartbeats 2000000 in
theorem Ok.enter {st : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String} {ended : Notice}
    (h : Ok s e A st) (ht : C5Frames.Linked s t) (hent : MergeEntered s e t.id t.«at») (hpos : StandsIn s st t) :
    Ok s e A (enter st t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' ok_entry_step
  all_goals first
    | exact ((Ok.holdsStart (Ok.forgetRunningAgent h) ht).lines)
    | exact C5Frames.linked_getD (Ok.holdsStart (Ok.forgetRunningAgent h) ht).lines _
    | (rw [forgetRunningAgent_tasks]; exact h.lines)
    | (rename_i hheld _ _
       unfold MergeEntered
       intro hd
       obtain ⟨j, hti, hjt⟩ := hpos hd
       rw [← forgetRunningAgent_tasks st t.id] at hti hjt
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

theorem Ok.moveOn {st : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord} (h : Ok s e A st)
    (hmv : MovesOn s e st ti) : Ok s e A (moveOn st ti c n w) := by
  have hev : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) :=
    fun hd => (hmv hd).2
  have hF := (SettleFrame.passAttested_frame st ti).1
  ok_unfold [Workflow.moveOn]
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

/-- A return of failed inputs, in a taken report's step or a `testing` event's: the inputs it returns enter where the
rule returns them. -/
def InputsReturn (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s →
    (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventTesting) ∧ st.s.attests = s.attests

/-- An input `returnAttested` enters, or a task a `Settle` returns (`returnLacking`), stands where the rule returns it.
-/
theorem input_entered {input : Task}
    (hrep : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventTesting)
    (ha : s.attests = true) (hl : C5Frames.Linked s input) (h0 : lastImplementation input ≠ 0) :
    C5Frames.EnteredByEvent s e input.id (lastImplementation input) := by
  rcases hl with ⟨hl, -⟩ | ⟨original, ho, hid, hline, -, -⟩
  · exact absurd (by unfold lastImplementation; simp [hl]) h0
  · have hE : C5Frames.InputReturnEntry s input.id (lastImplementation input) :=
      ⟨ha, original, ho, hid, (lastImplementation_line hline).symm⟩
    rcases hrep with hrep | hs | ht
    · exact Or.inl ⟨hrep.1, hrep.2, Or.inr (Or.inl hE)⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hs, Or.inr (Or.inr hE)⟩))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨ht, Or.inr (Or.inl hE)⟩))))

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
    (h : Ok s e A p) (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventTesting) ∧ s.attests = true) :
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
       exact input_entered hr ha (C5Frames.linked_getD h.lines _) h0)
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
    (hrep : C5Frames.DistinctTasks s →
      (e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨ e.kind = EventTesting) ∧ s.attests = true) :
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
       exact input_entered hr ha (C5Frames.linked_getD h.lines _) h0)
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
      exact Ok.returnMoved hp h0 fun _ => ⟨Or.inr (Or.inl he), hat⟩
    · split
      · exact Ok.rejoinAttester hp (Or.inr (Or.inl he)) hat hal
      · split
        · exact Ok.readForward hp
        · exact hp

theorem Ok.returnAttested {st : Stepping} {ti : Nat} {c : Handoff} (h : Ok s e A st)
    (hin : InputsReturn s e st)
    (hent : MergeEntered s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1)) :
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
  -- while a task verifies the failed inputs are held, each hold writing one task's wait
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (Ok s e A) (fun _ _ hp => Ok.waitVerifying hp) _ _ htells
  · rw [returnAttested_input_trace st ti c ha himp hins hf' hv, returnInputTrace_loop]
    exact forIn_inv (Ok s e A) htells fun _ _ p hp =>
      Ok.returnInputStep hp fun hd => ⟨(hin hd).1.imp_right Or.inr, (hin hd).2 ▸ ha⟩

/-- The task at `ti` of `st` returns, by the event, to the place a fail returns it to (`returnPlace`); the event
would also move it on from its place (where an attester's failed inputs return, it waits there for its attestation). -/
def ReturnsTo (s : State) (e : Event) (st : Stepping) (ti : Nat) (rt : Int64) : Prop :=
  C5Frames.DistinctTasks s →
    ((e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventTesting) ∧ st.s.attests = s.attests) ∧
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
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hrt : ReturnsTo s e st ti rt) :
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
      | exact (Ok.returnAttested h hin hent).lines
      | exact hin
      | exact hent

/-- The task at `ti` of `st` settles its review round by the event: it moves on, or returns where it
returns to by default. -/
def SettlesAt (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → (e.kind = EventReport ∧ Taken s e.report ∧ st.s.attests = s.attests) ∧
    taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id ((st.s.tasks.getD ti default).«at» + 1) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (returnPlace (st.s.tasks.getD ti default) 0)

theorem Ok.settleRound {st : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : Ok s e A st) (hset : SettlesAt s e st ti) :
    Ok s e A (settleRound st ti row before at' c n w) := by
  have hrej := (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have happ := (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  ok_unfold [Workflow.settleRound]
  have htk : (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.tasks = st.s.tasks := by
    rw [hrej.2]
  have hret : ReturnsTo s e (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2 ti 0 := by
    intro hd
    obtain ⟨hr, hti, hmo, hrt⟩ := hset hd
    have hat : (Workflow.rejectedAttestation st (st.s.tasks.getD ti default) row).2.s.attests = st.s.attests := by
      rw [hrej.2]
    rw [htk]
    exact ⟨⟨Or.inl ⟨hr.1, hr.2.1⟩, hat.trans hr.2.2⟩, hti, hrt, hmo⟩
  repeat' ok_step2
  all_goals first
    | exact hret
    | (unfold MovesOn
       intro hd
       obtain ⟨-, hti, hmo, -⟩ := hset hd
       rw [happ.2]
       exact ⟨hti, hmo⟩)

/-- Each task the settle can move on is, by the event, to enter the place after its own: the tasks that
run and wait for their attestation, on a plan that attests and does not linger. -/
def SettleOK (s : State) (e : Event) (st : Stepping) : Prop :=
  C5Frames.DistinctTasks s → (st.s.tasks.map (·.id)).Nodup ∧
    (st.s.attests = true → st.s.lingers = false → ∀ T ∈ st.s.tasks, T.state = TaskRunning →
      T.wait = WaitAttestation → C5Frames.EnteredByEvent s e T.id (T.«at» + 1))

set_option maxHeartbeats 1000000 in
theorem Ok.settlePass {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨
      e.kind = EventTesting ∧ C5Frames.TestingMoved s e) :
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
      | exact Ok.moveOn hx hmv
      | exact hxi'.skip
      | exact SettleFrame.rejoin_step hxi' (fun _ _ _ _ => hS n)
      | exact SettleFrame.move_step hxi' hS hxl hxN hr hw _ _ _ (SettleFrame.endingOf_task _ _ _ _ _)
  · try dsimp only
    repeat' split
    all_goals refine ⟨_, rfl, ?_, fun hd' => absurd hd' hd⟩
    all_goals first
      | exact hx
      | exact Ok.rejoinAttester hx hev hsa hsl
      | exact Ok.moveOn hx (fun hd' => absurd hd' hd)

/-- A pass of the settle keeps `SettleOK`: each task it leaves running and waiting for its attestation is one its
input held so (`SettleWaits.waits_pass`), so a later pass moves on only a task the settle's input could. -/
theorem SettleOK.pass {st : Stepping} (h : SettleOK s e st) : SettleOK s e (settlePass st) := by
  intro hd
  obtain ⟨hN, hw⟩ := h hd
  by_cases hg : st.s.attests = false ∨ st.s.lingers = true
  · rw [SettleFrame.pass_idle st hg]
    exact ⟨hN, hw⟩
  have hg' : st.s.attests = true ∧ st.s.lingers = false := by
    cases ha : st.s.attests <;> cases hl : st.s.lingers <;> simp_all
  have hids := (SettleFrame.settled_pass st hN).2.2.1
  refine ⟨by rw [hids]; exact hN, fun _ _ T hT hs hwa => ?_⟩
  obtain ⟨j, hj, hjT⟩ := List.getElem_of_mem hT
  have hget : (settlePass st).s.tasks.getD j default = T := by
    simp [List.getD_eq_getElem?_getD, hj, hjT]
  obtain ⟨hid, hplace, hrun, hwait⟩ :=
    SettleWaits.waits_pass st hN j (by rw [hget]; exact hs) (by rw [hget]; exact hwa)
  rw [hget] at hid hplace
  have hjl : j < st.s.tasks.length := by
    rw [← SettleFrame.length_of_ids hids]; exact hj
  have hmem : st.s.tasks.getD j default ∈ st.s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hjl, Option.getD_some]
    exact List.getElem_mem _
  rw [hid, hplace]
  exact hw hg'.1 hg'.2 _ hmem hrun hwait

/-- The settle, its pass repeated until a pass changes nothing, keeps `Ok`: each pass does. -/
theorem Ok.settleAttestations {st : Stepping} (h : Ok s e A st) (hset : SettleOK s e st)
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventSettle ∨
      e.kind = EventTesting ∧ C5Frames.TestingMoved s e) :
    Ok s e A (settleAttestations st) :=
  (SettleRepeat.settle_inv (fun x => Ok s e A x ∧ SettleOK s e x)
    (fun x hx => ⟨Ok.settlePass hx.1 hx.2 hev, SettleOK.pass hx.2⟩) st ⟨h, hset⟩).1

/-! ## The reports and their outputs -/

theorem report_cases (s : State) (r : Report) :
    InvalidReturnTo r ∨ NoRun s r ∨ StaleAttempt s r ∨
      (Serves s r ∧
        (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨
          (Case.task s r).state = TaskPassed ∧ PrimaryReport s r)) ∨
      AnotherAuthor s r ∨ RunSuperseded s r ∨ StaleEntryAhead s r ∨ StaleEntryBehind s r ∨ StalePlace s r ∨
      (Judged s r ∧ RefusedLater s r) ∨
      (∃ f, ConsumedRepair s r f) ∨ Taken s r := by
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
  by_cases ha : r.role = Architect
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hS, Or.inl ha⟩)))
  by_cases hnf : (taskIndex s.tasks (scopeTask s r)).2 = false
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hS, Or.inr (Or.inl hnf)⟩)))
  have hf : (taskIndex s.tasks (scopeTask s r)).2 = true := Bool.not_eq_false.mp hnf
  cases hRepair : repairReportOf s (Case.task s r) r
  case some f =>
    exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨f, hS, ha, hf, hRepair⟩))))))))))
  have hPrimary : PrimaryReport s r := hRepair
  by_cases hp : (Case.task s r).state = TaskPassed
  · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hS, Or.inr (Or.inr ⟨hp, hPrimary⟩)⟩)))
  have hO : OfTask s r := ⟨hS, ha, hf, hp, hPrimary⟩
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
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨⟨hW, h5a, h5b, h9⟩, hRL⟩))))))))))

/-! ## The effects of every step -/

theorem ok_init (t : Core.Time) (he : e.kind = EventReport) : Ok s e s.applied { s, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
    by simp [EventPull, he, EventReport, EventPullRequest], waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem ok_initPull (t : Core.Time) (he : e.kind = EventPullRequest)
    (ho : s.ownsPullRequest e.pullRequest.pullRequest = true) :
    Ok s e s.applied { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s,
    by simp [EventPull, he, ho], waiters_init s [], rfl, ⟨rfl, rfl⟩⟩

theorem ok_spend {st : Stepping} {r : Report} (h : Ok s e A st) :
    Ok s e (putApplied st.s.applied { key := r.key, report := r.body }) (spend st r) :=
  ⟨h.issue, h.owner, rfl, h.good, h.owed, h.lines, h.pull, h.waiters, h.generation, h.settings⟩

theorem good_refuse {st : Stepping} {status : Int64} {code w : String} (h : Ok s e A st) :
    Good s e (refuse st status code w).2 := (ok_emit' h rfl).good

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
      (expects_none (by simp only [closeOf]; decide) (by simp only [closeOf]; decide)) ih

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
    exact Or.inl ⟨o, hol, by rw [hfc]; rfl, Or.inr (Or.inl ⟨by rw [hfc]; rfl, he, hT, hm⟩)⟩
  · intro f hf hk
    simp only [List.nil_append] at hf
    exact absurd ((mem_emitted_close hf).symm.trans hk) (by decide)
  · intro o ho
    exact Or.inl (List.mem_filter.mp ho).1
  · simp [EventPull, he, EventReport, EventPullRequest]

theorem Ok.reportCIMergedDefects {st : Stepping} {t : Task} {r : Report} (h : Ok s e A st) :
    Ok s e A (reportCIMergedDefects st t r).2 := by
  unfold reportCIMergedDefects
  split
  · unfold ciMergedDefects
    simp only [Id.run_bind, Id.run_pure]
    generalize hp : (forIn r.failedTasks (st, true) _ : Id (Stepping × Bool)) = p
    have hp' : Ok s e A p.1 := by
      rw [← hp]
      refine C5Reach.forIn_keep (fun q : Stepping × Bool => Ok s e A q.1) h ?_
      intro _ _ q hq
      repeat' split
      all_goals first
        | exact hq
        | exact ok_emit' (ok_emit' hq (by decide)) (by decide)
    cases p
    exact hp'
  · exact h

theorem Pre.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (he : e.kind = EventReport)
    (h : C5Reach.Pre s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  induction h with
  | base row h => subst h; exact ok_takenWith hT he
  | keep _ _ _ ih => exact Ok.keepAttestations ih
  | merger _ _ ih => exact Ok.mergerCompleted (ok_update ih ih.lines)
  | plain f hq _ ih => exact ok_emit ih hq
  | rows _ _ ih => exact ok_update ih ih.lines
  | lateReview _ _ _ _ _ ih => exact Ok.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact Ok.tellPullRequestAtAnotherHead ih
  | ciDefects _ ih => exact Ok.reportCIMergedDefects ih
  | ite _ _ iha ihb => exact ok_ite iha ihb

theorem returnTarget_congr {a b : Task} (h1 : a.line = b.line) (h2 : a.«at» = b.«at») :
    returnTarget a = returnTarget b := by
  have hs : ∀ p, isStepPlace a p = isStepPlace b p := fun p => by
    unfold isStepPlace stepAt
    rw [h1]
  unfold returnTarget
  simp only [hs, h1, h2]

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

/-! ### What the testing decision and the `testing` event write

The `testing` event decides each task in turn (`testingDecisions`), so a decision after the first reads a stepping
earlier decisions wrote. `Kept` says what a move of one task leaves of every other: the same task with its rows, a
task that does not run or waits, or an input a failed attestation returned to its last implementation. `QState` says
what a decision that moves nothing writes. `TReach` is `C5Reach.ReachAt` with the guard of the report's own testing
decision (`statesDecide`). -/

namespace C5Testing

/-- `b` is `a` but for its told marks, its pending bounds and its effect counter. -/
def QState (a b : State) : Prop :=
  ∃ (told : List Told) (wb : List TestingWait) (le : Core.EffectID),
    b = { a with told, waitBounds := wb, lastEffect := le }

theorem QState.refl (a : State) : QState a a := ⟨a.told, a.waitBounds, a.lastEffect, rfl⟩

theorem QState.trans {a b c : State} (h1 : QState a b) (h2 : QState b c) : QState a c := by
  obtain ⟨t1, w1, l1, rfl⟩ := h1
  obtain ⟨t2, w2, l2, rfl⟩ := h2
  exact ⟨t2, w2, l2, rfl⟩

theorem qs_emit {a : State} {b : Stepping} (h : QState a b.s) (f : Effect) : QState a (emit b f).2.s :=
  h.trans ⟨b.s.told, b.s.waitBounds, _, rfl⟩

theorem qs_told {a : State} {b : Stepping} (h : QState a b.s) (l : List Told) :
    QState a ({ b with s.told := l } : Stepping).s :=
  h.trans ⟨l, b.s.waitBounds, b.s.lastEffect, rfl⟩

theorem qs_bounds {a : State} {b : Stepping} (h : QState a b.s) (l : List TestingWait) :
    QState a ({ b with s.waitBounds := l } : Stepping).s :=
  h.trans ⟨b.s.told, l, b.s.lastEffect, rfl⟩

theorem qs_tellTestingWait {a : State} {b : Stepping} (h : QState a b.s) (t : Task) (row : Row) (m : TestingMove) :
    QState a (tellTestingWait b t row m).s := by
  unfold tellTestingWait
  exact qs_emit h _

theorem qs_tellTestingBoundOnce {a : State} {b : Stepping} (h : QState a b.s) (t : Task) (row : Row) (entry : Run)
    (m : TestingMove) : QState a (tellTestingBoundOnce b t row entry m).s := by
  unfold tellTestingBoundOnce
  dsimp only
  split
  · exact h
  · exact qs_tellTestingWait (qs_told h _) _ _ _

theorem qs_askTestingBound {a : State} {b : Stepping} (h : QState a b.s) (w : TestingWait) :
    QState a (askTestingBound b w).s := by
  unfold askTestingBound
  exact qs_bounds (qs_emit h _) _

theorem qs_testingWaits {a : State} {b : Stepping} (h : QState a b.s) (t : Task) (row : Row) (entry : Run)
    (cause : String) (m : TestingMove) : QState a (testingWaits b t row entry cause m).s := by
  unfold testingWaits
  repeat' split
  all_goals first
    | exact h
    | exact qs_tellTestingWait h _ _ _
    | exact qs_tellTestingBoundOnce h _ _ _ _

theorem qs_tellTestingOnMain {a : State} {b : Stepping} (h : QState a b.s) (t : Task) (row : Row) (entry : Run)
    (m : TestingMove) (failed : List String) : QState a (tellTestingOnMain b t row entry m failed).s := by
  unfold tellTestingOnMain
  dsimp only
  split
  · exact h
  · exact qs_emit (qs_told h _) _

/-- The testing decision of the task at `ti` of `st` moves it (`C5Frames.TestingMovesAt`). -/
abbrev MovesAt (st : Stepping) (ti : Nat) : Prop := C5Frames.TestingMovesAt st (st.s.tasks.getD ti default)

/-- The event's wait names the report of the task at `ti` of `st` (`C5Frames.TestingWaitIs`). -/
abbrev WaitMatches (st : Stepping) (ti : Nat) (e : TestingEvent) : Prop :=
  C5Frames.TestingWaitIs e st.s (st.s.tasks.getD ti default)

theorem pair_ite {P : Bool × Stepping → Prop} {c : Prop} [Decidable c] {a b : Id (Bool × Stepping)}
    (ha : c → P (Id.run a)) (hb : ¬ c → P (Id.run b)) : P (Id.run (if c then a else b)) := by
  by_cases hc : c
  · rw [if_pos hc]; exact ha hc
  · rw [if_neg hc]; exact hb hc

theorem leaf {st X : Stepping} {ti : Nat} {b : Bool} (h1 : b = true → MovesAt st ti)
    (h2 : b = false → QState st.s X.s) :
    ((pure (b, X) : Id (Bool × Stepping)).run.1 = true → MovesAt st ti) ∧
      ((pure (b, X) : Id (Bool × Stepping)).run.1 = false →
        QState st.s (pure (b, X) : Id (Bool × Stepping)).run.2.s) :=
  ⟨h1, h2⟩

theorem ne_of_not_beq {a b : String} (h : ¬ (a == b) = true) : a ≠ b := fun e => h (by simp [e])

theorem no_main_of_len {l : List FailingCheck} {b : Bool} (h : ¬ l.length > 0) : ¬ (l ≠ [] ∧ b = true) :=
  fun hc => h (List.length_pos_iff.mpr hc.1)

theorem no_main_of_not {l : List FailingCheck} {b : Bool} (h : ¬ b = true) : ¬ (l ≠ [] ∧ b = true) :=
  fun hc => h hc.2

theorem no_main_of_not_emit {st : Stepping} {f : Effect} {t : Task} {row : Row} {l : List FailingCheck}
    (h : ¬ (failedOnMain (emit st f).2 t row).2 = true) : ¬ (l ≠ [] ∧ (failedOnMain st t row).2 = true) :=
  fun hc => h hc.2

/-- The testing decision moves its task only where it reads what `MovesAt` says; one that moves nothing writes the told
marks, the pending bounds and the effect counter alone. -/
theorem decideTesting_flag (st : Stepping) (ti : Nat) (cause : String) :
    ((decideTesting st ti cause).1 = true → MovesAt st ti) ∧
      ((decideTesting st ti cause).1 = false → QState st.s (decideTesting st ti cause).2.s) := by
  unfold decideTesting
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT]
  repeat' (apply pair_ite (P := fun p => (p.1 = true → MovesAt st ti) ∧ (p.1 = false → QState st.s p.2.s)) <;>
    intro)
  all_goals apply leaf
  all_goals intro hb
  all_goals first
    | exact absurd hb (by decide)
    | (repeat' (with_reducible first
         | apply qs_testingWaits
         | apply qs_askTestingBound
         | apply qs_tellTestingBoundOnce
         | apply qs_tellTestingOnMain
         | apply qs_emit)
       with_reducible exact QState.refl _)
    | (refine ⟨⟨TestingFrame.of_not_not_bool ‹_›, TestingFrame.eq_of_not_bne ‹_›⟩, ne_of_not_beq ‹_›,
         TestingFrame.eq_of_not_bne ‹_›, ?_⟩
       first
         | exact no_main_of_len ‹_›
         | exact no_main_of_not ‹_›
         | exact no_main_of_not_emit ‹_›)

theorem waitMatches_other {st : Stepping} {ti : Nat} {e : TestingEvent}
    (h : ¬ (e.cause == CauseHeadUnread || e.cause == CauseWaitBound) = true) : WaitMatches st ti e := by
  intro hc
  exact absurd (by rcases hc with hc | hc <;> simp [hc]) h

theorem waitMatches_same {st : Stepping} {ti : Nat} {e : TestingEvent}
    (h : ¬ (e.wait.task != (st.s.tasks.getD ti default).id ||
      e.wait.completed != (standingTester st.s (st.s.tasks.getD ti default)).1.completed ||
      e.wait.record != (standingTester st.s (st.s.tasks.getD ti default)).1.record ||
      e.wait.serial != (standingTester st.s (st.s.tasks.getD ti default)).1.serial) = true) :
    WaitMatches st ti e := by
  intro _
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h
  exact ⟨h.1.1.1, h.1.1.2, h.1.2, h.2⟩

theorem decided_leaf {st : Stepping} {ti : Nat} {e : TestingEvent} (hm : WaitMatches st ti e) :
    ((decideTesting st ti e.cause).1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
      ((decideTesting st ti e.cause).1 = false → QState st.s (decideTesting st ti e.cause).2.s) :=
  ⟨fun h => ⟨(decideTesting_flag st ti e.cause).1 h, hm⟩, (decideTesting_flag st ti e.cause).2⟩

theorem leaf' {st X : Stepping} {ti : Nat} {e : TestingEvent} {b : Bool}
    (h1 : b = true → MovesAt st ti ∧ WaitMatches st ti e) (h2 : b = false → QState st.s X.s) :
    ((pure (b, X) : Id (Bool × Stepping)).run.1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
      ((pure (b, X) : Id (Bool × Stepping)).run.1 = false →
        QState st.s (pure (b, X) : Id (Bool × Stepping)).run.2.s) :=
  ⟨h1, h2⟩

/-- One task's step of the `testing` event moves it only where its decision moves it and the event's wait is its
report's; a step that moves nothing writes the told marks, the pending bounds and the effect counter alone. -/
theorem testingEventStep_flag (st : Stepping) (ti : Nat) (e : TestingEvent) :
    ((testingEventStep st ti e).1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
      ((testingEventStep st ti e).1 = false → QState st.s (testingEventStep st ti e).2.s) := by
  unfold testingEventStep
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT]
  repeat' (with_reducible apply pair_ite (P := fun p => (p.1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
    (p.1 = false → QState st.s p.2.s)) <;> intro)
  all_goals first
    | exact decided_leaf (waitMatches_same ‹_›)
    | exact decided_leaf (waitMatches_other ‹_›)
    | (apply leaf'
       · intro hb; exact absurd hb (by decide)
       · intro _
         repeat' (with_reducible first
           | apply qs_tellTestingBoundOnce)
         with_reducible exact QState.refl _)

/-- A loop over `[k, k + n)` whose every pass yields, keeping an invariant indexed by the pass, keeps it. -/
theorem forIn_range'_inv {β : Type} (P : Nat → β → Prop) (f : Nat → β → Id (ForInStep β)) :
    ∀ (n k : Nat) (b : β), P k b →
      (∀ i b, k ≤ i → i < k + n → P i b → ∃ b', f i b = pure (ForInStep.yield b') ∧ P (i + 1) b') →
      P (k + n) (Id.run (forIn (List.range' k n) b f))
  | 0, k, b, h0, _ => h0
  | n + 1, k, b, h0, hs => by
    rw [List.range'_succ, List.forIn_cons]
    obtain ⟨b', hb, hP⟩ := hs k b (Nat.le_refl k) (by omega) h0
    rw [hb]
    have := forIn_range'_inv P f n (k + 1) b' hP fun i x h1 h2 hx => hs i x (by omega) (by omega) hx
    rw [show k + (n + 1) = k + 1 + n by omega]
    exact this

theorem forIn_range0_inv {β : Type} (P : Nat → β → Prop) (f : Nat → β → Id (ForInStep β)) (n : Nat) (b : β)
    (h0 : P 0 b) (hs : ∀ i b, i < n → P i b → ∃ b', f i b = pure (ForInStep.yield b') ∧ P (i + 1) b') :
    P n (Id.run (forIn (List.range' 0 n) b f)) := by
  simpa using forIn_range'_inv P f n 0 b h0 fun i x _ hi hx => hs i x (by omega) hx

theorem decisions_fin (I : Nat → Stepping → Bool → Prop) (R : Stepping → Prop) (n : Nat) (b0 : Stepping × Bool)
    (f : Nat → Stepping × Bool → Id (ForInStep (Stepping × Bool)))
    (hP : I n (Id.run (forIn (List.range' 0 n) b0 f)).1 (Id.run (forIn (List.range' 0 n) b0 f)).2)
    (hfin : ∀ st m, I n st m → R (if m = true then settleAttestations st else st)) :
    R (Id.run (if (Id.run (forIn (List.range' 0 n) b0 f)).2 = true then
      pure (settleAttestations (Id.run (forIn (List.range' 0 n) b0 f)).1)
      else pure (Id.run (forIn (List.range' 0 n) b0 f)).1 : Id Stepping)) := by
  have h := hfin _ _ hP
  split
  · rename_i hm
    rw [if_pos hm] at h
    exact h
  · rename_i hm
    rw [if_neg hm] at h
    exact h

/-- The decisions of the `testing` event, read pass by pass: an invariant of the pass's index, its stepping and
whether a decision moved a task so far, kept by each task's step, gives a property of the settle the event makes where
a decision moved a task, and of the stepping where none did. -/
theorem testingDecisions_inv (s : State) («at» : Core.Time) (e : TestingEvent) (I : Nat → Stepping → Bool → Prop)
    (R : Stepping → Prop) (h0 : I 0 { s, effects := [], «at» } false)
    (hstep : ∀ i st m, i < s.tasks.length → I i st m →
      I (i + 1) (testingEventStep st i e).2 (m || (testingEventStep st i e).1))
    (hfin : ∀ st m, I s.tasks.length st m → R (if m = true then settleAttestations st else st)) :
    R (testingDecisions s «at» e) := by
  unfold testingDecisions
  simp only [Id.run_bind, Std.Legacy.Range.forIn_eq_forIn_range']
  have hsz : [:s.tasks.length].size = s.tasks.length := by simp [Std.Legacy.Range.size]
  rw [hsz]
  refine decisions_fin I R _ _ _ ?_ hfin
  apply forIn_range0_inv (fun i (b : Stepping × Bool) => I i b.1 b.2)
  · exact h0
  · intro i b hi hb
    refine ⟨((testingEventStep b.1 i e).2, b.2 || (testingEventStep b.1 i e).1), ?_, hstep i b.1 b.2 hi hb⟩
    cases h : (testingEventStep b.1 i e).1 <;> simp [h]

/-! #### The rows of a task another task's move leaves -/

/-- `b` holds the rows of task `id` that `a` holds. -/
def RowsOf (id : String) (a b : Stepping) : Prop := ∀ p r, rowOf b.s.rows id p r = rowOf a.s.rows id p r

theorem RowsOf.refl (id : String) (a : Stepping) : RowsOf id a a := fun _ _ => rfl

theorem RowsOf.trans {id : String} {a b c : Stepping} (h1 : RowsOf id a b) (h2 : RowsOf id b c) : RowsOf id a c :=
  fun p r => (h2 p r).trans (h1 p r)

theorem RowsOf.of_eq {id : String} {a b : Stepping} (h : b.s.rows = a.s.rows) : RowsOf id a b :=
  fun p r => by rw [h]

theorem rowOf_filter (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = rowOf (rows.filter (·.task == id)) id p r
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : x.task = id
    · simp only [hx, beq_self_eq_true, ↓reduceIte, rowOf_cons, Bool.true_and]
      split
      · rfl
      · exact rowOf_filter id p r rows
    · have : (x.task == id) = false := by simpa using hx
      simp only [this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter id p r rows

theorem filter_set_of_false {α : Type} (p : α → Bool) {v : α} (hv : p v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i v).filter p = l.filter p
  | [], _, _ => rfl
  | a :: l, 0, h => by
    have ha : p a = false := h (by simp)
    simp [ha, hv]
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_of_false p hv l i fun hi => h (by simp; omega)]

theorem filter_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) :
    (putRow rows row).filter (·.task == id) = rows.filter (·.task == id) := by
  have hrow : (row.task == id) = false := by simpa using h
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hrow]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (fun x : Row => x.task == id) hrow rows i fun hi' => ?_
    have hk := (rowOrder_eq hc).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    simpa [hk] using hrow

/-- A row put of another task leaves the row of `id` that `rowOf` finds: `putRow` writes its own key alone. -/
theorem rowOf_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putRow rows row) id p r = rowOf rows id p r := by
  rw [rowOf_filter, filter_putRow_ne h, ← rowOf_filter]

theorem RowsOf.put {id : String} {a b : Stepping} {row : Row} (h : b.s.rows = putRow a.s.rows row)
    (hne : row.task ≠ id) : RowsOf id a b :=
  fun p r => by rw [h, rowOf_putRow_ne hne]

theorem enteredRow_task (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.task = t.id := by
  have hk := @rowOf_key s.rows t.id t.«at» step.role
  unfold enteredRow
  generalize rowOf s.rows t.id t.«at» step.role = p at hk
  obtain ⟨found, kept⟩ := p
  dsimp only at hk ⊢
  have hbind : ∀ (x : Id ReviewRead) (f : ReviewRead → Id (Row × Bool)), (x >>= f) = f x := fun _ _ => rfl
  cases kept
  all_goals
    simp only [Bool.false_eq_true, ↓reduceIte, hbind]
    repeat' split
    all_goals first | rfl | exact (hk rfl).1

theorem rows_forget (st : Stepping) (task : String) : (forgetRunningAgent st task).s.rows = st.s.rows := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq st task
  rw [h]

theorem rows_tellEnded (st : Stepping) (n : Notice) : (tellEnded st n).s.rows = st.s.rows := by
  unfold tellEnded
  split <;> rfl

theorem rows_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.rows = st.s.rows := by
  rw [mootOwed_eq]

theorem rows_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.rows = st.s.rows := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq st task by_
  rw [h]

theorem rows_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.rows = st.s.rows := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq st t step claim
  rw [h]

theorem rows_rememberHeld (st : Stepping) (task : String) : (rememberHeldRetroAgent st task).s.rows = st.s.rows := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq st task
  rw [h]

theorem rows_leftFrom (st : Stepping) (t : Task) (d : Int64) : (leftFrom st t d).s.rows = st.s.rows := by
  unfold leftFrom
  split
  · exact rows_mootOwed _ _ _
  · rfl

theorem rows_owe (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).s.rows = st.s.rows := rfl

theorem rows_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.rows = st.s.rows := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure]
  exact rows_mootAgentTask _ _ _

theorem rows_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    (takeMerge st t step claim n).s.rows = st.s.rows := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure]
  show (emit _ _).2.s.rows = _
  exact rows_tellEnded _ _

theorem rows_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.s.rows = st.s.rows := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | rfl
    | (simp only [emit]; exact rows_tellEnded _ _)
    | exact rows_tellEnded _ _

theorem rows_tellInputHead (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.rows = st.s.rows := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun x => x.s.rows = st.s.rows) rfl ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | simp only [ForInStep.run, emit]; exact h

theorem rows_queue (st : Stepping) (s : State) (T : Task) : (queueAttestationRead st s T).s.rows = st.s.rows := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | rfl | simp only [emit]

theorem rows_finishPass (st : Stepping) : (finishPass st).s.rows = st.s.rows := by
  unfold finishPass
  refine (SettleFrame.forIn_pos (P := fun n (p : Stepping × Nat) => p.2 = n ∧ p.1.s.rows = st.s.rows)
    _ _ _ ?_ ?_).2
  · refine ⟨rfl, ?_⟩
    refine forIn_invariant _ st _ (fun x : Stepping => x.s.rows = st.s.rows) rfl ?_
    intro _ x hx
    dsimp only
    split
    · exact hx
    · refine forIn_invariant _ x _ (fun y : Stepping => y.s.rows = st.s.rows) hx ?_
      intro _ y hy
      split
      · exact (rows_tellInputHead _ _ _ _ _).trans hy
      · exact hy
  · rintro n hn ⟨x, i⟩ ⟨hi, hx⟩
    dsimp only at hi hx ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hx⟩
    · split
      · exact ⟨_, rfl, rfl, (rows_queue _ _ _).trans hx⟩
      · exact ⟨_, rfl, rfl, (rows_queue _ _ _).trans hx⟩

theorem rows_finishRounds : ∀ (fuel : Nat) (st : Stepping), (finishRounds fuel st).s.rows = st.s.rows
  | 0, _ => rfl
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact rows_finishPass st
    · exact (rows_finishRounds fuel _).trans (rows_finishPass st)

theorem rows_finishAttested (st : Stepping) : (finishAttested st).s.rows = st.s.rows := by
  unfold finishAttested
  exact rows_finishRounds _ st

theorem rows_mergeAttested (st : Stepping) (ti : Nat) : (mergeAttested st ti).2.s.rows = st.s.rows := by
  have hq : ∀ (F : Stepping) (t : Task),
      (if onMain t = true then F else queueAttestationRead F F.s t).s.rows = F.s.rows := by
    intro F t
    split
    · rfl
    · exact rows_queue _ _ _
  unfold mergeAttested
  simp only [Id.run_bind]
  split
  · rename_i r heq
    revert heq
    refine SettleFrame.forIn_inv' (fun x : Option (Bool × Stepping) × Unit =>
      x.1 = some r → r.2.s.rows = st.s.rows) _ ?_ _ _ ?_
    · intro _ x _
      split
      · refine ⟨_, Or.inr rfl, fun h => ?_⟩
        cases h
        exact (hq _ _).trans (rows_finishAttested st)
      · exact ⟨_, Or.inl rfl, fun h => by cases h⟩
    · intro h
      cases h
  · exact (hq _ _).trans (rows_finishAttested st)

theorem rows_waitAttestation (st : Stepping) (j : Nat) : (waitAttestation st j).s.rows = st.s.rows := by
  unfold waitAttestation
  dsimp only
  split
  · exact (rows_forget _ _).trans (rows_mootOwed _ _ _)
  · rfl

theorem rows_passAttested (st : Stepping) (j : Nat) : (passAttested st j).2.s.rows = st.s.rows := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  have hR := rows_mergeAttested
    { st with s.tasks := putTask st.s.tasks j (SettleFrame.passRecorded st j).1 } j
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (SettleFrame.passRecorded st j).1 } j = R at hR ⊢
  split
  · split
    · exact (rows_waitAttestation _ _).trans hR
    · split
      · exact hR
      · exact hR
  · split <;> rfl

theorem ite_s_rows {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.rows = if c then a.s.rows else b.s.rows := by
  split <;> rfl

theorem ite_id_s_rows {c : Prop} [Decidable c] (a b : Id Stepping) :
    (Stepping.s (@ite (Id Stepping) c _ a b)).rows = if c then (Stepping.s a).rows else (Stepping.s b).rows := by
  split <;> rfl

theorem rowOf_ite {c : Prop} [Decidable c] (a b : List Row) (x : String) (p : Int64) (r : String) :
    rowOf (if c then a else b) x p r = if c then rowOf a x p r else rowOf b x p r := by
  split <;> rfl

theorem rowsOf_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) {x : String} (hx : t.id ≠ x) :
    RowsOf x st (enterReady st t step claim mb c reason n fromAgent failed) := by
  intro p r
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind, ite_s_rows, ite_id_s_rows, ite_self,
    rows_tellEnded, rows_mootOwed, rows_takeMerge, rows_remember, rows_mootAgentTask, rows_owe, emit, rowOf_ite]
  repeat' split
  all_goals first
    | rfl
    | exact rowOf_putRow_ne (by rw [enteredRow_task]; exact hx) p r
    | (rename_i hc
       refine rowOf_putRow_ne ?_ p r
       simp only [Bool.and_eq_true] at hc
       show (rowOf st.s.rows t.id t.«at» step.role).1.task ≠ x
       rw [(rowOf_key hc.1.1).1]
       exact hx)

theorem RowsOf.ite_run {x : String} {st : Stepping} {c : Prop} [Decidable c] {a b : Id Stepping}
    (ha : c → RowsOf x st a.run) (hb : ¬ c → RowsOf x st b.run) : RowsOf x st (if c then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

/-- An entry of a task found by its id writes the rows of that task alone. -/
theorem rowsOf_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hf : (taskIndex st.s.tasks t.id).2 = true) {x : String} (hx : t.id ≠ x) :
    RowsOf x st (enter st t mb c reason n) := by
  have hF := SettleFrame.frame_holdsStart (forgetRunningAgent st t.id) t mb c n
    (by rw [Rows.forgetRunningAgent_tasks]; exact hf)
  have hR := rows_holdsStart (forgetRunningAgent st t.id) t mb c n
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = q at hF hR ⊢
  obtain ⟨b, st2⟩ := q
  dsimp only at hF hR ⊢
  have hids : st2.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    rw [hF.1.2.2.1, Rows.forgetRunningAgent_tasks]
  have hf2 : (taskIndex st2.s.tasks t.id).2 = true := by rw [C5Frames.taskIndex_ids hids]; exact hf
  have hid2 : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id = t.id := SettleFrame.taskIndex_found hf2
  have hR2 : st2.s.rows = st.s.rows := hR.trans (rows_forget _ _)
  generalize st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default = t' at hid2 ⊢
  cases b
  · simp only [Bool.false_eq_true, ↓reduceIte]
    refine RowsOf.ite_run (fun _ => ?_) (fun _ => RowsOf.ite_run (fun _ => RowsOf.ite_run (fun _ => ?_) (fun _ => ?_))
      (fun _ => ?_))
    · exact RowsOf.of_eq ((rows_tellEnded _ _).trans hR2)
    · refine (RowsOf.of_eq hR2).trans (RowsOf.put (row := (enteredRow st2.s t' (stepAt t' t'.«at»).1).1) ?_ ?_)
      · simp only [Id.run_pure, rows_tellEnded, rows_waitAgent, rows_mootOwed]
      · rw [enteredRow_task, hid2]; exact hx
    · exact RowsOf.of_eq ((rows_tellEnded _ _).trans ((rows_waitAgent _ _ _ _ _).trans
        ((rows_mootOwed _ _ _).trans hR2)))
    · simp only [Id.run_pure]
      exact (RowsOf.of_eq hR2).trans (rowsOf_enterReady st2 t' _ _ _ _ _ _ _ _ (by rw [hid2]; exact hx))
  · simp only [↓reduceIte]
    exact RowsOf.of_eq ((rows_rememberHeld _ _).trans hR2)

/-- A task written at index `j` of a list of distinct ids, keeping that index's id, is found there by its id. -/
theorem found_set {l : List Task} {j : Nat} {u : Task} (hj : j < l.length) (hN : (l.map (·.id)).Nodup)
    (hu : u.id = (l.getD j default).id) : taskIndex (l.set j u) u.id = (j, true) := by
  have hN' : ((l.set j u).map (·.id)).Nodup := by rw [C5Frames.map_id_set hu.symm]; exact hN
  have h := SettleFrame.taskIndex_nodup hN' (n := j) (by simpa using hj)
  rwa [SettleFrame.getD_set_self hj] at h

/-- A move on of task `j` keeps every other task's rows. -/
theorem rowsOf_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {id : String}
    (hid : (st.s.tasks.getD j default).id ≠ id) : RowsOf id st (moveOn st j c n w) := by
  obtain ⟨hF, -⟩ := SettleFrame.passAttested_frame st j
  have hR := rows_passAttested st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hF hR ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hF hR
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    have hid1 : (st1.s.tasks.getD j default).id = (st.s.tasks.getD j default).id := SettleFrame.getD_id hF.1.2.2.1 j
    generalize hT : st1.s.tasks.getD j default = T at hid1
    have hMt := (SettleFrame.same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).1
    have hMr := rows_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hMt hMr ⊢
    have hR2 : st2.s.rows = st.s.rows := hMr.trans hR
    have hl2 : j < st2.s.tasks.length := by rw [hMt]; exact hl1
    have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [hMt]; exact hN1
    have hT2 : st2.s.tasks.getD j default = T := by rw [hMt, hT]
    split
    · refine RowsOf.of_eq ?_
      simp only [emit, rows_tellEnded, rows_forget]
      exact hR2
    · have hf : (taskIndex (st2.s.tasks.set j { T with «at» := T.«at» + 1 }) T.id).2 = true := by
        rw [found_set (u := { T with «at» := T.«at» + 1 }) hl2 hN2 (by rw [hT2])]
      refine (RowsOf.of_eq hR2).trans ?_
      intro p r
      exact rowsOf_enter { st2 with s.tasks := st2.s.tasks.set j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n hf (by show T.id ≠ id; rw [hid1]; exact hid) p r
  · simp only [↓reduceIte]
    split
    · exact RowsOf.of_eq hR
    · exact RowsOf.of_eq hR

/-- A move on of task `j` leaves every other task as it was or made done. -/
theorem frame_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettleFrame.Frame j st (moveOn st j c n w) := by
  obtain ⟨hF, -⟩ := SettleFrame.passAttested_frame st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hF ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hF
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    generalize hT : st1.s.tasks.getD j default = T
    have hS := SettleFrame.same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hS ⊢
    have hF2 : SettleFrame.Frame j st st2 := hF.same hS
    have hl2 : j < st2.s.tasks.length := by rw [hS.1]; exact hl1
    have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [hS.1]; exact hN1
    have hT2 : st2.s.tasks.getD j default = T := by rw [hS.1, hT]
    split
    · have h1 : SettleFrame.Frame j st (forgetRunningAgent st2 T.id) :=
        hF2.same (SettleFrame.same_forgetRunningAgent _ _)
      have h2 := SettleFrame.frame_set (forgetRunningAgent st2 T.id) j { T with state := doneState st2.s T }
        (by rw [Rows.forgetRunningAgent_tasks, hT2])
      exact ((h1.trans h2).same (SettleFrame.same_tellEnded _ _)).same (SettleFrame.same_emit _ _)
    · have hf : taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }) T.id = (j, true) :=
        found_set (u := { T with «at» := T.«at» + 1 }) hl2 hN2 (by rw [hT2])
      have hN3 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        unfold putTask
        rw [C5Frames.map_id_set (by rw [hT2])]; exact hN2
      have hE := SettleFrame.frame_enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n (by show (taskIndex _ T.id).2 = true; rw [hf]) hN3
      have hE' : SettleFrame.Frame j { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
          (enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
            { T with «at» := T.«at» + 1 } false c "" n) := by
        have h3 : (taskIndex ({ st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } } :
            Stepping).s.tasks ({ T with «at» := T.«at» + 1 } : Task).id).1 = j := by
          show (taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }) T.id).1 = j
          rw [hf]
        rw [h3] at hE
        exact hE
      have h2 := SettleFrame.frame_set st2 j { T with «at» := T.«at» + 1 } (by rw [hT2])
      exact ((hF2.trans h2).trans hE').same (SettleFrame.same_emit _ _)
  · simp only [↓reduceIte]
    split
    · exact hF.same (SettleFrame.same_emit _ _)
    · exact hF

/-! #### What another task's move leaves of the task at an index -/

/-- The task at index `j` of `b` is the one of `a`, with its rows; or one that does not run or waits; or one an input
return sent to its last implementation, where `A` (what the return needed) holds. The ids and the task's line are
`a`'s. -/
def Kept (A : Prop) (a b : Stepping) (j : Nat) : Prop :=
  b.s.tasks.map (·.id) = a.s.tasks.map (·.id) ∧
    (b.s.tasks.getD j default).line = (a.s.tasks.getD j default).line ∧
    ((b.s.tasks.getD j default = a.s.tasks.getD j default ∧ RowsOf (a.s.tasks.getD j default).id a b) ∨
      ((b.s.tasks.getD j default).state ≠ TaskRunning ∨ (b.s.tasks.getD j default).wait ≠ "") ∨
      A ∧ (b.s.tasks.getD j default).«at» = lastImplementation (b.s.tasks.getD j default))

theorem Kept.refl (A : Prop) (a : Stepping) (j : Nat) : Kept A a a j :=
  ⟨rfl, rfl, Or.inl ⟨rfl, RowsOf.refl _ _⟩⟩

theorem Kept.trans {A : Prop} {a b c : Stepping} {j : Nat} (h1 : Kept A a b j) (h2 : Kept A b c j) :
    Kept A a c j := by
  obtain ⟨hi1, hl1, h1⟩ := h1
  obtain ⟨hi2, hl2, h2⟩ := h2
  refine ⟨hi2.trans hi1, hl2.trans hl1, ?_⟩
  rcases h1 with ⟨he1, hr1⟩ | hn1 | hr1
  · rcases h2 with ⟨he2, hr2⟩ | hn2 | hr2
    · refine Or.inl ⟨he2.trans he1, hr1.trans ?_⟩
      rw [← he1]
      exact hr2
    · exact Or.inr (Or.inl hn2)
    · exact Or.inr (Or.inr hr2)
  · rcases h2 with ⟨he2, -⟩ | hn2 | hr2
    · rw [he2]; exact Or.inr (Or.inl hn1)
    · exact Or.inr (Or.inl hn2)
    · exact Or.inr (Or.inr hr2)
  · rcases h2 with ⟨he2, -⟩ | hn2 | hr2
    · rw [he2]; exact Or.inr (Or.inr hr1)
    · exact Or.inr (Or.inl hn2)
    · exact Or.inr (Or.inr hr2)

theorem Kept.mono {A B : Prop} {a b : Stepping} {j : Nat} (hAB : A → B) (h : Kept A a b j) : Kept B a b j := by
  obtain ⟨hi, hl, h⟩ := h
  refine ⟨hi, hl, ?_⟩
  rcases h with h | h | ⟨ha, h⟩
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr ⟨hAB ha, h⟩)

theorem Kept.congr {A : Prop} {a b c : Stepping} {j : Nat} (ht : c.s.tasks = b.s.tasks) (hr : c.s.rows = b.s.rows)
    (h : Kept A a b j) : Kept A a c j := by
  obtain ⟨hi, hl, h⟩ := h
  refine ⟨by rw [ht]; exact hi, by rw [ht]; exact hl, ?_⟩
  rcases h with ⟨he, hr'⟩ | hn | hret
  · exact Or.inl ⟨by rw [ht]; exact he, fun p r => by rw [hr]; exact hr' p r⟩
  · rw [ht]; exact Or.inr (Or.inl hn)
  · rw [ht]; exact Or.inr (Or.inr hret)

theorem Kept.of_same {A : Prop} {a b : Stepping} {j : Nat} (ht : b.s.tasks = a.s.tasks) (hr : b.s.rows = a.s.rows) :
    Kept A a b j :=
  ⟨by rw [ht], by rw [ht], Or.inl ⟨by rw [ht], RowsOf.of_eq hr⟩⟩

theorem Kept.emit {A : Prop} {a b : Stepping} {j : Nat} {f : Effect} (h : Kept A a b j) : Kept A a (emit b f).2 j :=
  Kept.congr rfl rfl h

theorem done_not_running (x : Task) : ({ x with state := TaskDone, wait := "" } : Task).state ≠ TaskRunning := by
  show TaskDone ≠ TaskRunning
  decide

/-- A write of another index's task that leaves every other task as it was or made done, and the rows of the task at
`j`, keeps the task at `j`. -/
theorem Kept.of_frame {A : Prop} {a b : Stepping} {k j : Nat} (hF : SettleFrame.Frame k a b) (hk : j ≠ k)
    (hR : RowsOf (a.s.tasks.getD j default).id a b) : Kept A a b j := by
  refine ⟨hF.1.2.2.1, ?_, ?_⟩
  · rcases hF.2 j hk with h | ⟨-, h⟩ <;> rw [h]
  · rcases hF.2 j hk with h | ⟨-, h⟩
    · exact Or.inl ⟨h, hR⟩
    · rw [h]; exact Or.inr (Or.inl (Or.inl (done_not_running _)))

/-- The task at an index past the list's end is the empty task, which does not run. -/
theorem Kept.past {A : Prop} {a b : Stepping} {j : Nat} (hids : b.s.tasks.map (·.id) = a.s.tasks.map (·.id))
    (hj : ¬ j < a.s.tasks.length) : Kept A a b j := by
  have hb : ¬ j < b.s.tasks.length := by rw [SettleFrame.length_of_ids hids]; exact hj
  have ha' : a.s.tasks.getD j default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj)]; rfl
  have hb' : b.s.tasks.getD j default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hb)]; rfl
  refine ⟨hids, by rw [ha', hb'], Or.inr (Or.inl (Or.inl ?_))⟩
  rw [hb']
  decide

/-- Two tasks at distinct indices of a list of distinct ids have distinct ids. -/
theorem id_ne {l : List Task} {i j : Nat} (hN : (l.map (·.id)).Nodup) (hi : i < l.length) (hj : j < l.length)
    (hij : i ≠ j) : (l.getD i default).id ≠ (l.getD j default).id := by
  intro he
  have hti := SettleFrame.taskIndex_nodup hN hi
  have htj := SettleFrame.taskIndex_nodup hN hj
  rw [he] at hti
  rw [hti] at htj
  exact hij (Prod.mk.inj htj).1

/-- A move on of the task at `i` keeps every other task. -/
theorem kept_moveOn (A : Prop) (st : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hi : i < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat} (hj : j ≠ i) :
    Kept A st (moveOn st i c n w) j := by
  have hF := frame_moveOn st i c n w hi hN
  by_cases hjl : j < st.s.tasks.length
  · exact Kept.of_frame hF hj (rowsOf_moveOn st i c n w hi hN (id_ne hN hi hjl (Ne.symm hj)))
  · exact Kept.past hF.1.2.2.1 hjl

theorem markAgentWait_tasks_rows (X : Stepping) (n : Nat) (i : String) (why : FailedInput) :
    (markAgentWait X n i why).s.tasks = X.s.tasks ∧ (markAgentWait X n i why).s.rows = X.s.rows := by
  obtain ⟨ws, h⟩ := markAgentWait_eq X n i why
  rw [h]
  exact ⟨rfl, rfl⟩

theorem kept_waitVerifying (A : Prop) (a : Stepping) (k j : Nat) : Kept A a (waitVerifying a k) j := by
  rcases waitVerifying_cases a k with h | ⟨-, h⟩
  · rw [h]; exact Kept.refl _ _ _
  · have hids : (waitVerifying a k).s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
      rw [h]; exact C5Frames.map_id_set rfl
    have hr : (waitVerifying a k).s.rows = a.s.rows := by rw [h]
    refine ⟨hids, ?_, ?_⟩
    · rcases waitVerifying_getD a k j with e | ⟨-, -, -, e⟩ <;> rw [e]
    · rcases waitVerifying_getD a k j with e | ⟨-, -, -, e⟩
      · exact Or.inl ⟨e, RowsOf.of_eq hr⟩
      · rw [e]
        exact Or.inr (Or.inl (Or.inr (by show WaitVerifying ≠ ""; decide)))

theorem kept_tellInputHead (A : Prop) (a : Stepping) (j : Nat) (input source verdict head : String) :
    Kept A a (tellInputHead a input source verdict head) j :=
  Kept.of_same (SettleFrame.same_tellInputHead _ _ _ _ _).1 (rows_tellInputHead _ _ _ _ _)

/-- An input's return writes the returned input alone: it stands at its last implementation, every other task as it
was, with its rows. -/
theorem kept_returnInputStep {A : Prop} (p : Stepping) (t : Task) (row : Row) (c : Handoff) (id : String)
    (hN : (p.s.tasks.map (·.id)).Nodup) (hA : A) (j : Nat) : Kept A p (returnInputStep p t row c id) j := by
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p t row c id hc]
    exact Kept.refl _ _ _
  have hc' := Bool.of_not_eq_true hc
  have hrev : revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = true := by
    simp only [Bool.or_eq_false_iff, Bool.not_eq_false'] at hc'
    exact hc'.1
  have hk : (taskIndex p.s.tasks id).1 < p.s.tasks.length := by
    refine Classical.byContradiction fun hn => ?_
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn)] at hrev
    exact absurd hrev (by decide)
  rw [returnInputStep_moved p t row c id hc']
  dsimp only
  generalize hk' : (taskIndex p.s.tasks id).1 = k at hk ⊢
  generalize hI : p.s.tasks.getD k default = I
  have hmv : returnedInput p.s id =
      { I with «at» := lastImplementation I, state := TaskRunning, wait := "", pass := I.pass + 1 } := by
    unfold returnedInput
    rw [hk', hI]
  rw [hmv]
  have hS := SettleFrame.same_leftFrom p I (lastImplementation I)
  have hLr := rows_leftFrom p I (lastImplementation I)
  generalize leftFrom p I (lastImplementation I) = q at hS hLr ⊢
  generalize hM : ({ I with «at» := lastImplementation I, state := TaskRunning, wait := "", pass := I.pass + 1 } :
    Task) = M
  have hMid : M.id = I.id := by rw [← hM]
  have hMline : M.line = I.line := by rw [← hM]
  have hMat : M.«at» = lastImplementation I := by rw [← hM]
  have hql : k < q.s.tasks.length := by rw [hS.1]; exact hk
  have hqN : (q.s.tasks.map (·.id)).Nodup := by rw [hS.1]; exact hN
  have hqk : q.s.tasks.getD k default = I := by rw [hS.1, hI]
  have hf : taskIndex (putTask q.s.tasks k M) M.id = (k, true) := found_set hql hqN (by rw [hqk, hMid])
  have hEF := Rows.enter_frame { q with s.tasks := putTask q.s.tasks k M } M true c "" default
    (by show Rows.key M = Rows.key ((putTask q.s.tasks k M).getD (taskIndex (putTask q.s.tasks k M) M.id).1 default)
        rw [hf]
        unfold putTask
        rw [SettleFrame.getD_set_self hql])
  have hidx : (taskIndex ({ q with s.tasks := putTask q.s.tasks k M } : Stepping).s.tasks M.id).1 = k := by
    show (taskIndex (putTask q.s.tasks k M) M.id).1 = k
    rw [hf]
  rw [hidx] at hEF
  have hER : ∀ x, M.id ≠ x → RowsOf x { q with s.tasks := putTask q.s.tasks k M }
      (enter { q with s.tasks := putTask q.s.tasks k M } M true c "" default) := fun x hx =>
    rowsOf_enter _ _ _ _ _ _ (by show (taskIndex (putTask q.s.tasks k M) M.id).2 = true; rw [hf]) hx
  generalize enter { q with s.tasks := putTask q.s.tasks k M } M true c "" default = P at hEF hER ⊢
  refine Kept.congr (markAgentWait_tasks_rows _ _ _ _).1 (markAgentWait_tasks_rows _ _ _ _).2 ?_
  refine Kept.congr (b := P) rfl rfl ?_
  have hPids : P.s.tasks.map (·.id) = p.s.tasks.map (·.id) := by
    rw [hEF.ids]
    show (q.s.tasks.set k M).map (·.id) = _
    rw [C5Frames.map_id_set (by rw [hqk, hMid]), hS.1]
  by_cases hjl : j < p.s.tasks.length
  · by_cases hjk : j = k
    · subst hjk
      have hkey := hEF.2.2
      have hPk : (P.s.tasks.getD j default).line = M.line ∧ (P.s.tasks.getD j default).«at» = M.«at» := by
        have : (putTask q.s.tasks j M).getD j default = M := by unfold putTask; exact SettleFrame.getD_set_self hql
        rw [this] at hkey
        simp only [Rows.key, Prod.mk.injEq] at hkey
        exact ⟨hkey.2.2.2, hkey.2.1⟩
      refine ⟨hPids, by rw [hPk.1, hMline, hI], Or.inr (Or.inr ⟨hA, ?_⟩)⟩
      show (P.s.tasks.getD j default).«at» = lastImplementation (P.s.tasks.getD j default)
      rw [hPk.2, hMat, lastImplementation_line (hPk.1.trans hMline)]
    · have hPj : P.s.tasks.getD j default = p.s.tasks.getD j default := by
        rw [hEF.2.1 j hjk]
        show (q.s.tasks.set k M).getD j default = _
        rw [SettleFrame.getD_set_ne hjk, hS.1]
      refine ⟨hPids, by rw [hPj], Or.inl ⟨hPj, ?_⟩⟩
      have hne : M.id ≠ (p.s.tasks.getD j default).id := by
        rw [hMid, ← hI]
        exact id_ne hN hk hjl (Ne.symm hjk)
      intro p' r
      exact (hER _ hne p' r).trans (by rw [show ({ q with s.tasks := putTask q.s.tasks k M } : Stepping).s.rows =
        p.s.rows from hLr])
  · exact Kept.past hPids hjl

/-- The entry of a task written at its own index `ti` keeps every other task, with its rows. -/
theorem kept_enter_at {A : Prop} (st q : Stepping) (ti j : Nat) (U : Task) (hS : q.s.tasks = st.s.tasks)
    (hR : q.s.rows = st.s.rows) (hU : U.id = (st.s.tasks.getD ti default).id) (hti : ti < st.s.tasks.length)
    (hN : (st.s.tasks.map (·.id)).Nodup) (hj : j ≠ ti) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Kept A st (enter { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n) j := by
  have hql : ti < q.s.tasks.length := by rw [hS]; exact hti
  have hqN : (q.s.tasks.map (·.id)).Nodup := by rw [hS]; exact hN
  have hf : taskIndex (putTask q.s.tasks ti U) U.id = (ti, true) := found_set hql hqN (by rw [hS, hU])
  have hEF := Rows.enter_frame { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n
    (by show Rows.key U = Rows.key ((putTask q.s.tasks ti U).getD (taskIndex (putTask q.s.tasks ti U) U.id).1 default)
        rw [hf]
        unfold putTask
        rw [SettleFrame.getD_set_self hql])
  have hidx : (taskIndex ({ q with s.tasks := putTask q.s.tasks ti U } : Stepping).s.tasks U.id).1 = ti := by
    show (taskIndex (putTask q.s.tasks ti U) U.id).1 = ti
    rw [hf]
  rw [hidx] at hEF
  have hids : (enter { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n).s.tasks.map (·.id) =
      st.s.tasks.map (·.id) := by
    rw [hEF.ids]
    show (q.s.tasks.set ti U).map (·.id) = _
    rw [C5Frames.map_id_set (by rw [hS, hU]), hS]
  by_cases hjl : j < st.s.tasks.length
  · have hPj : (enter { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n).s.tasks.getD j default =
        st.s.tasks.getD j default := by
      rw [hEF.2.1 j hj]
      show (q.s.tasks.set ti U).getD j default = _
      rw [SettleFrame.getD_set_ne hj, hS]
    refine ⟨hids, by rw [hPj], Or.inl ⟨hPj, ?_⟩⟩
    have hne : U.id ≠ (st.s.tasks.getD j default).id := by
      rw [hU]
      exact id_ne hN hti hjl (Ne.symm hj)
    intro p r
    exact (rowsOf_enter _ _ _ _ _ _ (by show (taskIndex (putTask q.s.tasks ti U) U.id).2 = true; rw [hf]) hne p r).trans
      (by rw [show ({ q with s.tasks := putTask q.s.tasks ti U } : Stepping).s.rows = st.s.rows from hR])
  · exact Kept.past hids hjl

/-- A return of failed inputs by the task at `ti` keeps every other task, but the inputs it holds for a verifying
(which then wait) and those it sends to their last implementation, where the plan attests. -/
theorem kept_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) (hN : (st.s.tasks.map (·.id)).Nodup)
    {j : Nat} (hj : j ≠ ti) : Kept (st.s.attests = true) st (returnAttested st ti c).2 j := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact Kept.refl _ _ _
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact Kept.refl _ _ _
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  have hW : Kept (st.s.attests = true) st (waitAttestation st ti) j := by
    by_cases hjl : j < st.s.tasks.length
    · exact Kept.of_frame (SettleFrame.frame_waitAttestation st ti) hj (RowsOf.of_eq (rows_waitAttestation st ti))
    · exact Kept.past (SettleFrame.frame_waitAttestation st ti).1.2.2.1 hjl
  have h1 : Kept (st.s.attests = true) st
      (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)) j := by
    unfold failedTells
    refine C5Reach.forIn_keep (fun q : Stepping => Kept (st.s.attests = true) st q j) hW fun _ _ b hb => ?_
    show Kept _ st (tellInputHead b _ _ _ _) j
    exact hb.trans (kept_tellInputHead _ _ _ _ _ _ _)
  rcases Bool.eq_false_or_eq_true (aTaskVerifies st.s.tasks) with hv | hv
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (fun q : Stepping => Kept (st.s.attests = true) st q j)
      (fun x k hx => hx.trans (kept_waitVerifying _ _ _ _)) _ _ h1
  · rw [returnAttested_input_trace st ti c ha himp hins hf' hv, returnInputTrace_loop]
    refine C5Reach.forIn_keep (fun q : Stepping => Kept (st.s.attests = true) st q j) h1 fun _ _ b hb => ?_
    show Kept _ st (returnInputStep b _ _ _ _) j
    exact hb.trans (kept_returnInputStep b _ _ _ _ (by rw [hb.1]; exact hN) ha j)

/-- A return of the task at `ti` keeps every other task, but the inputs its failed attestation holds or sends back. -/
theorem kept_returnWork (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord) (hti : ti < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat} (hj : j ≠ ti) :
    Kept (st.s.attests = true) st (returnWork st ti rt c reason n w) j := by
  have hr := kept_returnAttested (c := c) st ti hN hj
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : returnAttested st ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = st := by
      have := returnAttested_false (c := c) (st := st) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · exact Kept.refl _ _ _
    · generalize hT : P.s.tasks.getD ti default = T
      have hK := kept_enter_at (A := P.s.attests = true) P (leftFrom P T (returnPlace T rt)) ti j
        { T with wait := "", «at» := returnPlace T rt, pass := T.pass + 1 }
        (SettleFrame.same_leftFrom _ _ _).1 (rows_leftFrom _ _ _) (by rw [← hT]) hti hN hj true c reason n
      apply Kept.emit
      exact hK
  · simp only [↓reduceIte]
    split
    · exact Kept.congr rfl rfl hr
    · exact hr

/-- `standingTester` reads the rows of the task it is given alone, and its run only for the run it answers. -/
theorem standingTester_rows {a b : State} {t : Task} (h : ∀ p r, rowOf a.rows t.id p r = rowOf b.rows t.id p r) :
    (standingTester a t).2.2 = (standingTester b t).2.2 ∧ (standingTester a t).1 = (standingTester b t).1 := by
  unfold standingTester
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT, h]
  constructor <;> (repeat' split) <;> rfl

/-! #### `TReach`: a taken report's path with its testing decision's guard -/

/-- `C5Reach.ReachAt` with the guard of the report's own testing decision: `decideTesting` decides a tester's report
that states a check states serial (`statesDecide`). -/
inductive TReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → TReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : C5Reach.Pre s t r st →
      TReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      C5Reach.Pre s t r st → TReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : C5Reach.Pre s t r st → TReach s t r (settleRound st (Case.index s r) row before at' c n w)
  | testing {st : Stepping} : statesDecide r = true → C5Reach.Pre s t r st →
      TReach s t r (decideTesting st (Case.index s r) testingCauseReport).2
  | plain {st : Stepping} (f : Effect) : Quiet f → TReach s t r st → TReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : TReach s t r a → TReach s t r b →
      TReach s t r (if p then a else b)

theorem TReach.reachAt {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : TReach s t r st) :
    C5Reach.ReachAt s t r st := by
  induction h with
  | pre hp => exact C5Reach.ReachAt.pre hp
  | moveOn c n w hp => exact C5Reach.ReachAt.moveOn c n w hp
  | returnWork c reason n w hp => exact C5Reach.ReachAt.returnWork c reason n w hp
  | settleRound row before at' c n w hp => exact C5Reach.ReachAt.settleRound row before at' c n w hp
  | testing _ hp => exact C5Reach.ReachAt.testing hp
  | plain f hq _ ih => exact C5Reach.ReachAt.plain f hq ih
  | ite _ _ iha ihb => exact C5Reach.ReachAt.ite iha ihb

/-- The output of a taken report: a `TReach` stepping, after the attestations settle. -/
def TFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, TReach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem tfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : p → TFinishes s t r a.run) (hb : ¬ p → TFinishes s t r b.run) :
    TFinishes s t r (if p then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

theorem tfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : TReach s t r st) :
    TFinishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem tfinishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : TReach s t r st) :
    TFinishes s t r (report.settleStep st) := ⟨st, h, rfl⟩

theorem TReach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : TReach s t r st) (hq : Quiet f) : TReach s t r (emit st f).2 := TReach.plain f hq h

theorem treach_ite {s : State} {t : Core.Time} {r : Report} {a b : Stepping} {p : Prop} [Decidable p]
    (ha : p → TReach s t r a) (hb : ¬ p → TReach s t r b) : TReach s t r (if p then a else b) := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

/-- The guard of `report`'s testing branch: the report's task stands at testing, and the report states a check states
serial of a testing step. -/
theorem statesDecide_of {a b : Bool} {r : Report} (h : (a && (statesDecide r && b)) = true) : statesDecide r = true := by
  simp only [Bool.and_eq_true] at h
  exact h.2.1

open Lean Elab Tactic Meta in
/-- One step of `TReach` or `C5Reach.Pre` by the head of the stepping the goal names (`C5Reach.reach_at_step`), each
branch reading its condition. -/
elab "treach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``Workflow.C5Reach.Pre
  unless pre || tgt.getAppFn.constName? == some ``Workflow.C5Testing.TReach do
    throwError "treach_step: no step for {tgt}"
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    if !pre && inner.getAppFn.constName? == some ``Workflow.decideTesting then
      return ← `(tactic| apply TReach.testing)
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine C5Reach.Pre.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
    else `(tactic| refine TReach.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply C5Reach.Pre.ite)
    | some ``ite, false => `(tactic| refine treach_ite (fun _ => ?_) (fun _ => ?_))
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply TReach.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply TReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply TReach.settleRound)
    | _, false => `(tactic| apply TReach.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply C5Reach.Pre.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply C5Reach.Pre.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply C5Reach.Pre.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply C5Reach.Pre.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply C5Reach.Pre.rows)
    | _, true => throwError "treach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

set_option maxHeartbeats 1000000 in
/-- `report_tfinishes` where the report is of the task's current run. -/
theorem report_tfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    TFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (first | (intro _) | with_reducible apply tfinishes_ite)
  all_goals first | with_reducible apply tfinishes_settle | with_reducible apply tfinishes_settle'
  all_goals repeat' treach_step
  all_goals first
    | (apply C5Reach.Pre.base'; rfl)
    | exact statesDecide_of ‹_›

set_option maxHeartbeats 1000000 in
/-- `report_tfinishes` where the report is not of the task's current run: it decides no testing. -/
theorem report_tfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    TFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, g1, g2, g3, fc, l1,
    l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (first | (intro _) | with_reducible apply tfinishes_ite)
  all_goals first | with_reducible apply tfinishes_settle | with_reducible apply tfinishes_settle'
  all_goals repeat' treach_step
  all_goals (apply C5Reach.Pre.base'; rfl)

/-- A taken report's output is a `TReach` stepping, settled. -/
theorem report_tfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    TFinishes s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_tfinishes_current h hC
  · exact report_tfinishes_left h hC

end C5Testing

/-! ### The testing decision -/

/-- The places the testing decision moves the task `t` it decides to: the place after its own, a place the walk takes
from its own (the named return of its test record), its return target, or its own place again. -/
def TestingPlace (issue : String) (t : Task) (p : Int64) : Prop :=
  p = t.«at» + 1 ∨ 0 < p ∧ returnRefusal issue t t.«at» Testing p = "" ∨ p = returnTarget t ∨ p = t.«at»

/-- A return to `returnPlace`, whose named place, where there is one, is one the walk takes from the task's place, is a
place the testing decision moves the task to. -/
theorem returnPlace_testing (issue : String) (t : Task) (rt : Int64)
    (hr : 0 < rt → returnRefusal issue t t.«at» Testing rt = "") : TestingPlace issue t (returnPlace t rt) := by
  unfold returnPlace
  dsimp only
  split
  · rename_i h
    exact Or.inr (Or.inl ⟨h, hr h⟩)
  · split
    · exact Or.inr (Or.inr (Or.inl rfl))
    · exact Or.inr (Or.inr (Or.inr rfl))

/-- The walk's refusal of a return reads the task's id and line and the site it is given, not where the task stands. -/
theorem returnRefusal_congr {a b : Task} (hid : a.id = b.id) (hline : a.line = b.line) (issue : String)
    (site : Int64) (reported : Phase) (n : Int64) :
    returnRefusal issue a site reported n = returnRefusal issue b site reported n := by
  have hs : ∀ p, isStepPlace a p = isStepPlace b p := fun p => by unfold isStepPlace stepAt; rw [hline]
  have ht : ∀ p, stepAt a p = stepAt b p := fun p => by unfold stepAt; rw [hline]
  have hc : stepCount a = stepCount b := by unfold stepCount; simp only [hs, hline]
  unfold returnRefusal
  simp only [hid, hline, hs, hc, ht]

/-- The effects the testing decision emits beside its move are quiet. -/
theorem quiet_decision {f : Effect} (h : TestingFrame.DecisionKind f.kind) : Quiet f := by
  unfold Quiet
  rcases h with h | h | h <;> rw [h] <;> decide

/-- The testing decision of the task at `ti` keeps `Ok` at a taken report or a `testing` event where, once that
task's tester's report stands and it waits on nothing else, the task is found at `ti` by its id and the event enters it
at each place the decision moves it to (`hmv`). -/
theorem ok_testingKeeps {st : Stepping} {ti : Nat}
    (hev : e.kind = EventReport ∧ Taken s e.report ∨ e.kind = EventTesting)
    (hmv : (standingTester st.s (st.s.tasks.getD ti default)).2.2 = true → (st.s.tasks.getD ti default).wait = "" →
      C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
        ∀ p, TestingPlace s.issue (st.s.tasks.getD ti default) p →
          C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id p) :
    TestingFrame.Keeps (Ok s e A) st ti where
  emit _ _ hf h := ok_emit h (quiet_decision hf)
  told _ _ h := ok_update h h.lines
  bounds _ _ h := ok_update h h.lines
  evidence q row entry fails _ h := by
    obtain ⟨E, hE⟩ := TestingFrame.settleTesterEvidence_eq q ti row entry fails
    rw [hE]
    exact ok_update h h.lines
  movedAt _ _ h := ok_update h h.lines
  moveOn q _ _ _ hq hS hw h := Ok.moveOn h fun hd => by
    rw [hq]
    obtain ⟨hti, hE⟩ := hmv hS hw hd
    exact ⟨hti, hE _ (Or.inl rfl)⟩
  returnWork q rt _ _ _ _ hq hS hw hr _ h := by
    rw [hq] at hr
    refine Ok.returnWork h fun hd => ?_
    rw [hq]
    obtain ⟨hti, hE⟩ := hmv hS hw hd
    exact ⟨⟨hev, h.settings.1⟩, hti,
      hE _ (returnPlace_testing _ _ rt fun hp => by rw [← h.issue]; exact hr hp), hE _ (Or.inl rfl)⟩

/-- The report's own task, as a stepping the report reaches before it moves a task holds it, at a testing step,
enters by a report that states a check states serial each place the testing decision moves it to
(`C5Frames.ReportEntry`). -/
theorem pre_testing_entered {t : Core.Time} {P : Stepping} {p : Int64} (hT : Taken s e.report)
    (he : e.kind = EventReport) (hsd : statesDecide e.report = true) (hp : C5Reach.Pre s t e.report P)
    (hd : C5Frames.DistinctTasks s)
    (hph : (stepAt (P.s.tasks.getD (Case.index s e.report) default)
      (P.s.tasks.getD (Case.index s e.report) default).«at»).1.phase = Testing)
    (hq : TestingPlace s.issue (P.s.tasks.getD (Case.index s e.report) default) p) :
    C5Frames.EnteredByEvent s e (P.s.tasks.getD (Case.index s e.report) default).id p := by
  obtain ⟨-, h1, h2, h3⟩ := pre_src hT hp hd
  have hs : stepAt (Case.task s e.report) (Case.task s e.report).«at» =
      stepAt (P.s.tasks.getD (Case.index s e.report) default)
        (P.s.tasks.getD (Case.index s e.report) default).«at» := by
    rw [← h2]
    exact Rows.stepAt_congr h3.symm _
  refine Or.inl ⟨he, hT, Or.inl ⟨h1, ?_⟩⟩
  rcases hq with hq | ⟨hq0, hr⟩ | hq | hq
  · exact Or.inl (by rw [hq, h2])
  · refine Or.inr (Or.inr (Or.inr (Or.inr ⟨hsd, by rw [hs]; exact hph, hq0, ?_⟩)))
    rw [← h2, ← returnRefusal_congr h1 h3]
    exact hr
  · exact Or.inr (Or.inr (Or.inl (by rw [hq]; exact returnTarget_congr h3 h2)))
  · exact Or.inr (Or.inr (Or.inr (Or.inl (by rw [hq, h2]))))

theorem TReach.ok {t : Core.Time} {st : Stepping} (hT : Taken s e.report) (he : e.kind = EventReport)
    (h : C5Testing.TReach s t e.report st) :
    Ok s e (putApplied s.applied { key := e.report.key, report := e.report.body }) st := by
  induction h with
  | pre hp => exact Pre.ok hT he hp
  | moveOn c n w hp =>
    refine Ok.moveOn (Pre.ok hT he hp) (fun hd => ?_)
    obtain ⟨hti, h1, h2, -⟩ := pre_src hT hp hd
    exact ⟨hti, Or.inl ⟨he, hT, Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩⟩
  | returnWork c reason n w hp =>
    refine Ok.returnWork (Pre.ok hT he hp) fun hd => ?_
    obtain ⟨hti, h1, h2, h3⟩ := pre_src hT hp hd
    refine ⟨⟨Or.inl ⟨he, hT⟩, hp.kept.2.1⟩, hti, Or.inl ⟨he, hT, Or.inl ⟨h1, ?_⟩⟩,
      Or.inl ⟨he, hT, Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩⟩
    unfold returnPlace
    dsimp only
    split
    · exact Or.inr (Or.inl rfl)
    · split
      · exact Or.inr (Or.inr (Or.inl (returnTarget_congr h3 h2)))
      · exact Or.inr (Or.inr (Or.inr (Or.inl h2)))
  | settleRound row before at' c n w hp =>
    refine Ok.settleRound (Pre.ok hT he hp) fun hd => ?_
    obtain ⟨hti, h1, h2, h3⟩ := pre_src hT hp hd
    refine ⟨⟨he, hT, hp.kept.2.1⟩, hti, Or.inl ⟨he, hT, Or.inl ⟨h1, Or.inl (by rw [h2])⟩⟩,
      Or.inl ⟨he, hT, Or.inl ⟨h1, ?_⟩⟩⟩
    unfold returnPlace
    dsimp only
    split
    · rename_i hgt
      exact absurd hgt (by decide)
    · split
      · exact Or.inr (Or.inr (Or.inl (returnTarget_congr h3 h2)))
      · exact Or.inr (Or.inr (Or.inr (Or.inl h2)))
  | @testing P hsd hp =>
    exact TestingFrame.decideTesting_keeps
      (ok_testingKeeps (st := P) (ti := Case.index s e.report) (Or.inl ⟨he, hT⟩) fun hS _ hd =>
        ⟨(pre_src hT hp hd).1, fun _ hq =>
          pre_testing_entered hT he hsd hp hd (TestingFrame.standingTester_ok hS).2.2 hq⟩)
      (Pre.ok hT he hp) testingCauseReport
  | plain f hq _ ih => exact ok_emit ih hq
  | ite _ _ iha ihb => exact ok_ite iha ihb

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
  obtain ⟨st, hR, hout⟩ := C5Testing.report_tfinishes (t := e.«at») hT
  have hok := TReach.ok hT he hR
  refine ⟨st, hout, Ok.settleAttestations hok (fun hd => ?_) (Or.inl ⟨he, hT⟩)⟩
  obtain ⟨hw, hids⟩ := C5Reach.ReachAt.reached (s := s) (r := e.report) hT hR.reachAt
  have hid := hids hd
  simp only [C5Reach.ids] at hid
  refine ⟨by rw [hid]; exact hd, fun ha hl T hT' hs hwt => ?_⟩
  rcases hw T hT' hs hwt with ⟨t0, ht0, hid0, hat, hs0, hw0⟩ | ⟨hid0, hat⟩
  · exact Or.inl ⟨he, hT, Or.inr (Or.inr ⟨hok.settings.1 ▸ ha, hok.settings.2 ▸ hl, t0, ht0, hid0, hs0, Or.inl hw0,
      by rw [hat]⟩)⟩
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
  refine ⟨?_, Or.inr (Or.inl ⟨he, hown, hf, rfl, Or.inl rfl⟩)⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The held task at `ti` of `st` enters its place again, by the event (a merge's end of its hold): an entry of the
event. -/
def EndsHold (s : State) (e : Event) (st : Stepping) (ti : Nat) : Prop :=
  C5Frames.DistinctTasks s → taskIndex st.s.tasks (st.s.tasks.getD ti default).id = (ti, true) ∧
    C5Frames.EnteredByEvent s e (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»

theorem Ok.endHold {st : Stepping} {ti : Nat} {reason : String} {w : StepRecord} (h : Ok s e A st)
    (hen : EndsHold s e st ti) : Ok s e A (endHold st ti reason w) := by
  ok_unfold [Workflow.endHold]
  repeat' ok_step2
  all_goals first
    | exact h.lines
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
  refine ⟨?_, Or.inr (Or.inl ⟨he, hown, hf, rfl, Or.inr ⟨hm, rfl⟩⟩)⟩
  rw [hid]
  exact Prod.ext rfl hf

/-- The end of a hold as work on main (`applyOnMain`, LEGION 2026-12-18 20:12Z): a move on, then the moved task's
passed head written. -/
theorem Ok.applyOnMain {st : Stepping} {at' : Core.Time} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    {head : String} (h : Ok s e A st) (hmv : MovesOn s e st ti) : Ok s e A (applyOnMain st at' ti c n w head) := by
  have h0 : Ok s e A { st with s.movedAt := at' } := ok_update h h.lines
  have hm : Ok s e A (Workflow.moveOn { st with s.movedAt := at' } ti c n w) := Ok.moveOn h0 hmv
  unfold Workflow.applyOnMain
  exact ok_update hm
    (C5Frames.lines_putTask hm.lines (C5Frames.linked_of_fields (C5Frames.linked_getD hm.lines ti) rfl rfl))

set_option maxHeartbeats 1000000 in
theorem good_pullRequestEvent {t : Core.Time} (he : e.kind = EventPullRequest) :
    Good s e (pullRequestEvent s t e.pullRequest).2 := by
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run]
  repeat' split
  all_goals (try dsimp only)
  all_goals first
    | (with_reducible exact good_nil)
    | (with_reducible show Good _ _ (moveOn _ _ _ _ _).effects
       exact (Ok.moveOn (ok_update (ok_initPull t he (by simp_all)) (C5Frames.lines_refl s))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
    | (with_reducible show Good _ _ (applyOnMain _ _ _ _ _ _ _).effects
       exact (Ok.applyOnMain (ok_initPull t he (by simp_all))
        (movesOn_pull he (by simp_all) (by simp_all) _ rfl)).good)
    | (with_reducible show Good _ _ (endHold _ _ _ _).effects
       exact (Ok.endHold (ok_initPull t he (by simp_all))
        (endsHold_pull he (by simp_all) (by simp_all) (settled_states (by assumption)) _ rfl)).good)
    | (with_reducible show Good _ _ (tellPullRequestAtAnotherHead _ _ _ _).effects
       exact (Ok.tellPullRequestAtAnotherHead (ok_initPull t he (by simp_all))).good)
    | exact good_nil
    | exact (ok_initPull t he (by simp_all)).good

/-! ## The held starts' events -/

theorem ok_initAt (t : Core.Time) (he : e.kind ≠ EventPullRequest) :
    Ok s e s.applied { s, effects := [], «at» := t } :=
  ⟨rfl, rfl, rfl, good_nil, fun _ ho => Or.inl ho, C5Frames.lines_refl s, by simp [EventPull, he],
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

theorem ok_startClose {st : Stepping} {f : Effect} (h : Ok s e A st) (hk : f.kind = EffectClose)
    (hc : StartCloseOK s e st.effects f) : Ok s e A (emit st f).2 := by
  have hk' : ({ f with id := st.s.lastEffect + 1 } : Effect).kind = EffectClose := hk
  refine ⟨h.issue, h.owner, h.applied, good_append h.good (paired_cons_plain ?_ ?_ trivial) ?_ ?_, ?_, h.lines,
    h.pull, h.waitersAppend _, h.generation, h.settings⟩
  · rw [hk']; decide
  · exact expects_none (by rw [hk']; decide) (by rw [hk']; decide)
  · intro g hg _
    simp only [List.mem_singleton] at hg
    subst hg
    obtain ⟨h1, h2, w, hn, ha⟩ := hc
    exact Or.inr ⟨h1, h2, w, hn.mono fun x hx => List.mem_append_left _ hx, ha⟩
  · intro g hg hm
    simp only [List.mem_singleton] at hg
    subst hg
    exact absurd (hk'.symm.trans hm) (by decide)
  · intro o ho
    exact (h.owed o ho).imp id OwedBy.mono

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

/-- A wait `invalidAgentWait` keeps stands at its task's place. -/
theorem invalidAgentWait_at {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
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
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hw
    exact hw.2

/-- `holdsStart` that holds nothing keeps the id, line and place of the task at `t`'s index. -/
theorem holdsStart_task {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} {ti : Nat}
    (hti : (taskIndex st.s.tasks t.id).1 = ti)
    (hat : (st.s.tasks.getD ti default).id = t.id ∧ (st.s.tasks.getD ti default).line = t.line ∧
      (st.s.tasks.getD ti default).«at» = t.«at»)
    (hf : (holdsStart st t mb c n).1 = false) :
    ((holdsStart st t mb c n).2.s.tasks.getD ti default).id = t.id ∧
      ((holdsStart st t mb c n).2.s.tasks.getD ti default).line = t.line ∧
      ((holdsStart st t mb c n).2.s.tasks.getD ti default).«at» = t.«at» := by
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
      · refine (forIn_inv (StartInv s e) ?_ ?_).1.good
        · refine ⟨(forIn_inv (ReconcileInv s e) hinit ?_).1, (forIn_inv (ReconcileInv s e) hinit ?_).2.1⟩
          all_goals
            intro _ _ b hb
            reconcile_pass
        · intro _ _ b hb
          start_pass
    · split
      · exact (ok_initAt at_ he).good
      · refine (forIn_inv (StartInv s e) ⟨ok_initAt at_ he, fun _ h => h⟩ ?_).1.good
        intro _ _ b hb
        start_pass

/-! ## The settles and the hand-off of a busy agent's start -/

/-- A task with no line stands in no step. -/
theorem stepAt_nil {t : Task} {p : Int64} (h : t.line = []) : (stepAt t p).2 = false := by
  unfold stepAt
  rw [h]
  split
  · rfl
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, List.length_nil] at hc
    exact absurd (Int64.le_trans (Int64.not_lt.mp hc.1) (Int64.not_lt.mp hc.2)) (by decide)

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

/-! ### The `testing` event -/

/-- Two properties each write of the testing decision keeps, together. -/
theorem testingKeeps_and {K₁ K₂ : Stepping → Prop} {st : Stepping} {ti : Nat} (h₁ : TestingFrame.Keeps K₁ st ti)
    (h₂ : TestingFrame.Keeps K₂ st ti) : TestingFrame.Keeps (fun q => K₁ q ∧ K₂ q) st ti where
  emit q f hf h := ⟨h₁.emit q f hf h.1, h₂.emit q f hf h.2⟩
  told q l h := ⟨h₁.told q l h.1, h₂.told q l h.2⟩
  bounds q ws h := ⟨h₁.bounds q ws h.1, h₂.bounds q ws h.2⟩
  evidence q row entry fails hq h := ⟨h₁.evidence q row entry fails hq h.1, h₂.evidence q row entry fails hq h.2⟩
  movedAt q m h := ⟨h₁.movedAt q m h.1, h₂.movedAt q m h.2⟩
  moveOn q c n w hq hS hw h := ⟨h₁.moveOn q c n w hq hS hw h.1, h₂.moveOn q c n w hq hS hw h.2⟩
  returnWork q rt c reason n w hq hS hw hr hm h :=
    ⟨h₁.returnWork q rt c reason n w hq hS hw hr hm h.1, h₂.returnWork q rt c reason n w hq hS hw hr hm h.2⟩

/-- A task the `testing` event can hold for its attestation at `place`, in a state whose task ids are distinct: one its
decision enters at the place after (`C5Frames.TestingEntry`). -/
def TestingSrc (s : State) (id : String) (place : Int64) : Prop :=
  C5Frames.DistinctTasks s → C5Frames.TestingEntry s id (place + 1)

/-- What the `testing` event's steppings keep: `Ok`, who waits for attestation, and the ids. -/
def TestingOk (s : State) (e : Event) (A : List Applied) (q : Stepping) : Prop :=
  Ok s e A q ∧ C5Reach.Reached s (TestingSrc s) q

/-- The task at index `j` of a stepping of the `testing` event, read from the input (`C5Testing.Kept`): the input's
task there, with its rows; a task that does not run or waits; or a task an earlier decision's failed attestation
returned, as an input, to its last implementation, which needed a report that could move its task. -/
def Unmoved (s : State) (q : Stepping) (j : Nat) : Prop :=
  C5Testing.Kept (C5Frames.TestingStands s ∧ s.attests = true) { s, effects := [], «at» := 0 } q j

/-- What the `testing` event's steppings keep before the decision of the task at `i`: `TestingOk`, and each task from
`i` on as `Unmoved` reads it. -/
def TestingAt (s : State) (e : Event) (A : List Applied) (i : Nat) (q : Stepping) : Prop :=
  TestingOk s e A q ∧ (C5Frames.DistinctTasks s → ∀ j, i ≤ j → Unmoved s q j)

/-- What the decision of the task at `i` keeps: `TestingOk`, and each task after `i` as `Unmoved` reads it. -/
def TestingAfter (s : State) (e : Event) (A : List Applied) (i : Nat) (q : Stepping) : Prop :=
  TestingOk s e A q ∧ (C5Frames.DistinctTasks s → ∀ j, i < j → Unmoved s q j)

/-- The task a decision moves, its report standing and it waiting on nothing else, is the input's task with its rows,
whose decision can move it, or one an earlier decision returned to its last implementation: some report could move
its task, and each place the decision moves it to is one the `testing` event's decisions enter
(`C5Frames.TestingEntry`). -/
theorem unmoved_entry {st : Stepping} {i : Nat} (hU : Unmoved s st i) (hl : C5Frames.LinesFrom s st.s.tasks)
    (hS : (standingTester st.s (st.s.tasks.getD i default)).2.2 = true) (hw : (st.s.tasks.getD i default).wait = "")
    {p : Int64} (hp : TestingPlace s.issue (st.s.tasks.getD i default) p) :
    C5Frames.TestingStands s ∧ C5Frames.TestingEntry s (st.s.tasks.getD i default).id p := by
  obtain ⟨hids, -, hU⟩ := hU
  obtain ⟨hok, hrun, hph⟩ := TestingFrame.standingTester_ok hS
  rcases hU with ⟨hT, hR⟩ | hn | ⟨⟨hst, ha⟩, hat⟩
  · have hi : i < s.tasks.length := by
      have := TestingFrame.standing_lt hS
      rwa [SettleFrame.length_of_ids hids] at this
    have hmem : s.tasks.getD i default ∈ s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      exact List.getElem_mem hi
    have hsr := C5Testing.standingTester_rows (a := st.s) (b := s) (t := s.tasks.getD i default) (fun p r => hR p r)
    simp only at hT
    rw [hT] at hS hw hp ⊢
    have hdec : C5Frames.TestingDecides s (s.tasks.getD i default) := ⟨hsr.1 ▸ hS, hw⟩
    refine ⟨⟨_, hmem, hdec⟩, _, hmem, rfl, Or.inl ⟨hdec, ?_⟩⟩
    rcases hp with hp | hp | hp | hp
    · exact Or.inl hp
    · exact Or.inr (Or.inl hp)
    · exact Or.inr (Or.inr (Or.inl (hp.trans (returnTarget_congr rfl rfl))))
    · exact Or.inr (Or.inr (Or.inr hp))
  · rcases hn with hn | hn
    · exact absurd hrun hn
    · exact absurd hw hn
  · rcases C5Frames.linked_getD hl i with ⟨hnil, -⟩ | ⟨t0, ht0, hid, hl0, -, -⟩
    · rw [stepAt_nil hnil] at hok
      exact absurd hok (by decide)
    have hli : lastImplementation t0 = (st.s.tasks.getD i default).«at» := by
      rw [hat]
      exact lastImplementation_line hl0
    have hst0 : stepAt t0 (lastImplementation t0) =
        stepAt (st.s.tasks.getD i default) (st.s.tasks.getD i default).«at» := by
      rw [hli]
      exact Rows.stepAt_congr hl0 _
    refine ⟨hst, t0, ht0, hid, Or.inr ⟨hst, ha, by rw [hst0]; exact hok, by rw [hst0]; exact hph, ?_⟩⟩
    rcases hp with hp | ⟨hp0, hr⟩ | hp | hp
    · exact Or.inl (by rw [hp, hli])
    · refine Or.inr (Or.inl ⟨hp0, ?_⟩)
      rw [hli, returnRefusal_congr hid hl0]
      exact hr
    · exact Or.inr (Or.inr (Or.inl (hp.trans (returnTarget_congr hl0.symm hli.symm))))
    · exact Or.inr (Or.inr (Or.inr (by rw [hp, hli])))

/-- The decision of the task at `i` at the `testing` event keeps `TestingAfter`: the task it moves is found by its id
where it stands and the event enters it at each place the decision moves it to (`unmoved_entry`); every other task
keeps what `Unmoved` reads of it, a returned input because a report could move its task (`C5Testing.kept_returnWork`).
-/
theorem testingAt_keeps {st : Stepping} {i : Nat} (he : e.kind = EventTesting) (h : TestingAt s e A i st) :
    TestingFrame.Keeps (TestingAfter s e A i) st i := by
  have hent : (standingTester st.s (st.s.tasks.getD i default)).2.2 = true → (st.s.tasks.getD i default).wait = "" →
      C5Frames.DistinctTasks s → ∀ p, TestingPlace s.issue (st.s.tasks.getD i default) p →
        C5Frames.TestingStands s ∧ C5Frames.TestingEntry s (st.s.tasks.getD i default).id p :=
    fun hS hw hd _ hp => unmoved_entry (h.2 hd i (Nat.le_refl i)) h.1.1.lines hS hw hp
  have hO := ok_testingKeeps (A := A) (st := st) (ti := i) (Or.inr he) fun hS hw hd =>
    ⟨SettleFrame.taskIndex_nodup (by show (C5Reach.ids st.s.tasks).Nodup; rw [h.1.2.2 hd]; exact hd)
      (TestingFrame.standing_lt hS), fun _ hp =>
      Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨he, Or.inl (hent hS hw hd _ hp).2⟩))))⟩
  have hR := C5Reach.reached_keeps (s := s) (src := TestingSrc s) (st := st) (ti := i) fun hS hw _ hd =>
    (hent hS hw hd _ (Or.inl rfl)).2
  have hTO := testingKeeps_and hO hR
  have hlen : ∀ q : Stepping, q.s.tasks = st.s.tasks →
      (standingTester st.s (st.s.tasks.getD i default)).2.2 = true → i < q.s.tasks.length := fun q hq hS => by
    rw [hq]; exact TestingFrame.standing_lt hS
  have hnd : ∀ q : Stepping, TestingOk s e A q → C5Frames.DistinctTasks s → (q.s.tasks.map (·.id)).Nodup :=
    fun q hq hd => by show (C5Reach.ids q.s.tasks).Nodup; rw [hq.2.2 hd]; exact hd
  exact {
    emit := fun q f hf hq => ⟨hTO.emit q f hf hq.1, fun hd j hj => C5Testing.Kept.congr rfl rfl (hq.2 hd j hj)⟩
    told := fun q l hq => ⟨hTO.told q l hq.1, fun hd j hj => C5Testing.Kept.congr rfl rfl (hq.2 hd j hj)⟩
    bounds := fun q ws hq => ⟨hTO.bounds q ws hq.1, fun hd j hj => C5Testing.Kept.congr rfl rfl (hq.2 hd j hj)⟩
    evidence := fun q row entry fails hqt hq => by
      refine ⟨hTO.evidence q row entry fails hqt hq.1, fun hd j hj => ?_⟩
      obtain ⟨E, hE⟩ := TestingFrame.settleTesterEvidence_eq q i row entry fails
      rw [hE]
      exact C5Testing.Kept.congr rfl rfl (hq.2 hd j hj)
    movedAt := fun q m hq => ⟨hTO.movedAt q m hq.1, fun hd j hj => C5Testing.Kept.congr rfl rfl (hq.2 hd j hj)⟩
    moveOn := fun q c n w hqt hS hw hq => ⟨hTO.moveOn q c n w hqt hS hw hq.1, fun hd j hj =>
      (hq.2 hd j hj).trans (C5Testing.kept_moveOn _ q i c n w (hlen q hqt hS) (hnd q hq.1 hd) (Nat.ne_of_gt hj))⟩
    returnWork := fun q rt c reason n w hqt hS hw hr hm hq => ⟨hTO.returnWork q rt c reason n w hqt hS hw hr hm hq.1,
      fun hd j hj => (hq.2 hd j hj).trans ((C5Testing.kept_returnWork q i rt c reason n w (hlen q hqt hS)
        (hnd q hq.1 hd) (Nat.ne_of_gt hj)).mono fun ha =>
          ⟨(hent hS hw hd _ (Or.inl rfl)).1, hq.1.1.settings.1 ▸ ha⟩)⟩ }

/-- A stepping of the `testing` event that keeps `TestingOk`, after a decision moved a task, is settled only where the
event moves each task it settles: a task waiting for its attestation waited so in the input, or the event's decision
holds it. -/
theorem testing_settleOK {st : Stepping} (he : e.kind = EventTesting) (hm : C5Frames.TestingMoved s e)
    (h : TestingOk s e A st) : SettleOK s e st := by
  intro hd
  refine ⟨by show (C5Reach.ids st.s.tasks).Nodup; rw [h.2.2 hd]; exact hd, fun ha hl T hT hs hw => ?_⟩
  rcases h.2.1 T hT hs hw with ⟨t0, ht0, hid0, hat, hs0, hw0⟩ | hsrc
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨he, Or.inr (Or.inr ⟨hm, h.1.settings.1 ▸ ha,
      h.1.settings.2 ▸ hl, t0, ht0, hid0, hs0, Or.inl hw0, by rw [hat]⟩)⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨he, Or.inl (hsrc hd)⟩))))

/-- The first decision of the `testing` event that moves a task reads the input but for its told marks, its pending
bounds and its effect counter: the decision moves a task of the input (`C5Frames.TestingMoved`). -/
theorem moved_of_first {st : Stepping} {i : Nat} {te : TestingEvent} (hi : i < s.tasks.length)
    (hq : C5Testing.QState s st.s) (hM : C5Testing.MovesAt st i) (hW : C5Testing.WaitMatches st i te) (ht : e.testing = te)
    : C5Frames.TestingMoved s e := by
  obtain ⟨told, wb, le, hst⟩ := hq
  obtain ⟨ss, effs, at'⟩ := st
  simp only at hst
  subst hst ht
  have hmem : s.tasks.getD i default ∈ s.tasks := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
    exact List.getElem_mem hi
  exact ⟨s.tasks.getD i default, hmem, hM, hW⟩

/-- The `testing` event's effects: each task's testing decision, the settle of the attestations where a decision moved
a task, and the drop of a wait's pending bound. -/
theorem good_testing (he : e.kind = EventTesting) : Good s e (testingEvent s e.«at» e.testing).2 := by
  have hD : Ok s e s.applied (testingDecisions s e.«at» e.testing) := by
    refine C5Testing.testingDecisions_inv s e.«at» e.testing
      (fun i st m => TestingAt s e s.applied i st ∧ (m = true → C5Frames.TestingMoved s e) ∧
        (m = false → C5Testing.QState s st.s)) (Ok s e s.applied)
      ⟨⟨⟨ok_initAt e.«at» (by rw [he]; decide), C5Reach.Waits.input, fun _ => rfl⟩,
        fun _ _ _ => C5Testing.Kept.of_same rfl rfl⟩, fun h => absurd h (by decide),
        fun _ => C5Testing.QState.refl s⟩ ?_ ?_
    · rintro i st m hi ⟨hT, hm, hq⟩
      have hT' := TestingFrame.testingEventStep_keeps (testingAt_keeps (A := s.applied) he hT)
        ⟨hT.1, fun hd j hj => hT.2 hd j (Nat.le_of_lt hj)⟩ e.testing
      refine ⟨⟨hT'.1, fun hd j hj => hT'.2 hd j hj⟩, fun hmv => ?_, fun hf => ?_⟩
      · cases hm0 : m
        · rw [hm0, Bool.false_or] at hmv
          obtain ⟨hM, hW⟩ := (C5Testing.testingEventStep_flag st i e.testing).1 hmv
          exact moved_of_first hi (hq hm0) hM hW rfl
        · exact hm hm0
      · rw [Bool.or_eq_false_iff] at hf
        exact (hq hf.1).trans ((C5Testing.testingEventStep_flag st i e.testing).2 hf.2)
    · rintro st m ⟨hT, hm, -⟩
      cases m
      · exact hT.1.1
      · exact Ok.settleAttestations hT.1.1 (testing_settleOK he (hm rfl) hT.1) (Or.inr (Or.inr ⟨he, hm rfl⟩))
  unfold testingEvent
  dsimp only
  split
  · exact (ok_update hD hD.lines).good
  · exact hD.good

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
  obtain ⟨⟨⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, -⟩, -⟩, hrole⟩, hph⟩, hcl⟩ := hg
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
      rcases hlink with ⟨hl, -⟩ | ⟨original, ho, hi, hline, -, -⟩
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
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id) =
        b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    have hlt' : ti < (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).getD ti default =
        { b.s.tasks.getD ti default with state := TaskRunning } := C5Frames.getD_set_self hlt
    have hidx : C5Frames.DistinctTasks s →
        taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
          (b.s.tasks.getD ti default).id = (ti, true) := fun hd => by
      have h1 := C5Frames.taskIndex_nodup (by rw [hids2, hbi hd]; exact hd) hlt'
      rw [hget] at h1
      exact h1
    refine ⟨Ok.enter (ok_update hb (C5Frames.lines_putTask hb.lines (C5Frames.linked_of_fields hlink rfl rfl)))
      (C5Frames.linked_of_fields hlink rfl rfl) hentry (fun hd => ⟨ti, hidx hd, hget⟩), fun hd => ?_⟩
    have hf : (taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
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
      refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨he, Or.inl ⟨ha, hl, T0, hT0, by rw [hw0], hs0, ?_,
        by rw [hw0]⟩⟩))))
      by_cases hv : (T0.wait != WaitVerifying) = true
      · have hr : releasedTask T0 = T0 := by simp only [releasedTask, hv, ↓reduceIte]
        rw [hr] at hw
        exact Or.inl hw
      · right
        simpa using hv

/-- A `Settle`'s effects: the waits for a verifying end where no task verifies, the attestations settle, the runs over
end, the held tasks are released, the joins made again, and the tasks whose own head's read lacks an input return
(`doc.go`, "A Settle at time t"). -/
theorem good_settle {t : Core.Time} (he : e.kind = EventSettle) : Good s e (settle s t).2 := by
  have h0 : Ok s e s.applied { s, effects := [], «at» := t } := ok_initAt t (by rw [he]; decide)
  have h1 := Ok.settleAttestations (Ok.releaseVerifying h0) (settleOK_released he) (Or.inr (Or.inl he))
  have h2 := Ok.endOverRuns (starting := none) h1 (Or.inl he)
  have h3 := Ok.releaseHeldRetro h2 he fun hd => by
    rw [endOverRuns_tasks]
    exact (SettleFrame.settled_settle _ (by rw [releaseVerifying_ids]; exact hd)).2.2.1.trans
      (releaseVerifying_ids _)
  exact (Ok.returnLacking (Ok.joinCarried h3) he).good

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
        exact good_pullRequestEvent (beq_iff_eq.mp h3)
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
        by_cases h10 : (e.kind == EventTesting) = true
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
          exact good_testing (beq_iff_eq.mp h10)
        · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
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

/-- The events at which a rule of the copy withdraws an obligation (doc.go, "Rules of Step"); a delivery and any other
work point withdraw nothing. -/
def Withdrawing (e : Event) : Prop :=
  e.kind = EventReport ∨ e.kind = EventPullRequest ∨ e.kind = EventAgentAvailable ∨
    e.kind = EventWorkPoint ∧ e.point.kind = "start" ∨ e.kind = EventAwaitAgent ∨ e.kind = EventSettle ∨
    e.kind = EventSettleStart ∨ e.kind = EventTesting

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
        e.agentStart.failed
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
  obtain ⟨⟨⟨⟨⟨⟨⟨-, hat⟩, -⟩, -⟩, -⟩, -⟩, -⟩, -⟩ := hg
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
  have ha : (step s e).2[i].kind ≠ EffectAwaitAgent := by
    rcases hk with hk | hk <;> rw [hk] <;> decide
  simp [expects, hr, ha]

/--
C5 (b): a `Close` is emitted only for an owed task in `s.owed`, with outcome `delivered` only on a
delivered event naming its effect, and `advanced` only on a taken report of that task's run.
-/
theorem close_only_at_outcome : CloseOnlyAtOutcome step := fun s e => (step_good s e).2.1

/-- The workflow core moots a step obligation or a held start, never a notice. -/
theorem workflow_moot_kind (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) : f.moot.kind = ObligationStep ∨ f.moot.kind = "start" :=
  ((step_good s e).2.2 f hf hk).kind

/-- A step obligation is mooted as entry superseded or run end, or, no longer wanted, only where the event moves the
owed task off its place (`LeaveCause`, LEGION's decision of 2026-12-19 04:37:14Z); a held start by a withdrawal word. -/
theorem workflow_moot_reason (s : State) (e : Event) (f : Effect)
    (hf : f ∈ (step s e).2) (hk : f.kind = EffectMoot) :
    (f.moot.kind = ObligationStep → f.moot.by_ = Core.EntrySuperseded ∨ f.moot.by_ = Core.RunEnd ∨
      f.moot.by_ = Core.NoLongerWanted ∧ ∃ o, (o ∈ s.owed ∨ OwedBy (step s e).2 o) ∧
        f.moot.subject = subjectOf s.issue o.task o.place o.role o.entry ∧ f.moot.episode = o.effect ∧
        LeaveCause s e o) ∧
      (f.moot.kind = "start" → StartWithdrawalWord f.moot.by_) := by
  rcases (step_good s e).2.2 f hf hk with ⟨o, ho, hm, h⟩ | ⟨hs, _, _, hw⟩
  · refine ⟨fun _ => ?_, fun hs => ?_⟩
    · rcases h with h | h | h
      · exact Or.inl h.1
      · exact Or.inr (Or.inl h.1)
      · exact Or.inr (Or.inr ⟨h.1, o, ho, by rw [hm], by rw [hm], h.2⟩)
    · have hstep : f.moot.kind = ObligationStep := by rw [hm]
      rw [hstep] at hs
      exact absurd hs (by decide)
  · refine ⟨fun hp => ?_, fun _ => hw.word⟩
    rw [hs] at hp
    exact absurd hp (by decide)

theorem step_rest {s : State} {e : Event} (h1 : e.kind ≠ EventReport) (h2 : e.kind ≠ EventDelivered)
    (h3 : e.kind ≠ EventPullRequest) (h4 : e.kind ≠ EventAgentAvailable)
    (h7 : e.kind ≠ EventAwaitAgent) (h8 : e.kind ≠ EventSettle) (h9 : e.kind ≠ EventSettleStart)
    (h10 : e.kind ≠ EventTesting) (h6 : ¬ (e.kind = EventWorkPoint ∧ e.point.kind = "start")) : step s e = (s, []) := by
  have h6' : (e.kind == EventWorkPoint && e.point.kind == "start") = false := by
    rw [Bool.eq_false_iff]
    intro h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    exact h6 h
  simp only [step, beq_eq_false_iff_ne.mpr h1, beq_eq_false_iff_ne.mpr h2, beq_eq_false_iff_ne.mpr h3,
    beq_eq_false_iff_ne.mpr h4, beq_eq_false_iff_ne.mpr h7, beq_eq_false_iff_ne.mpr h8,
    beq_eq_false_iff_ne.mpr h9, beq_eq_false_iff_ne.mpr h10, h6', Bool.false_eq_true, ↓reduceIte]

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
  by_cases h10 : e.kind = EventTesting
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h10))))))
  · exfalso
    rw [step_rest h1 h2 h3 h4 h7 h8 h9 h10 h6] at hf
    exact List.not_mem_nil hf

/--
C5 (d): the work point of a step's delivery or of a notice changes nothing and emits nothing; the work
point of a held start closes only that start, `started`.
-/
theorem work_point_closes_nothing : WorkPointClosesNothing step := by
  intro s e hk
  refine ⟨fun hs => step_rest (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide) (by rw [hk]; decide)
    fun h => hs h.2, fun f hf hc => ?_⟩
  rcases (step_good s e).2.1 f hf hc with ⟨_, _, _, ⟨_, he, _⟩ | ⟨_, he, _⟩⟩ | ⟨hs, ho, w, hn, hat⟩
  · exact absurd (hk.symm.trans he) (by decide)
  · exact absurd (hk.symm.trans he) (by decide)
  · rcases hat with ⟨he, _⟩ | ⟨_, _, hep, hsub⟩
    · exact absurd (hk.symm.trans he) (by decide)
    · exact ⟨hs, hn.2.2.1.trans hep.symm, hsub.symm, ho⟩

/-! ### A report refused unspent, sent again -/

theorem noOpen_refuse {s : State} {t : Core.Time} {status : Int64} {code w : String} :
    ∀ f ∈ (refuse { s, effects := [], «at» := t } status code w).2, f.kind ≠ EffectOpen := by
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
  decide

theorem merge_take_cause_coverage :
    MergeTakeCause mergedWithOwed (step mergedWithOwed (NewReport 200 planner)).2 (owedAt 2 Merger "m") := by
  refine ⟨⟨((step mergedWithOwed (NewReport 200 planner)).2.getD 2 default), ?_, ?_, ?_, ?_, ?_⟩,
    mergedWithOwed.tasks.getD 0 default, ?_, ?_, ?_, ?_⟩ <;> decide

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
    decide
  obtain ⟨-, o, -, -, -, g, hg, hk⟩ :=
    h mergedWithOwed (NewReport 200 planner)
      ((step mergedWithOwed (NewReport 200 planner)).2.getD 0 default) (by decide) (by decide)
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
  decide

theorem resend_opens_nothing_coverage :
    let first := step reentered (NewReport 200 staleTester)
    let second := step first.1 (NewReport 200 staleTester)
    first.1.owed = second.1.owed ∧
    (second.2.getD 0 default).owe.resent = true ∧
    kinds second.2 = [EffectOweEntry, EffectRefuse] := by
  decide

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
  decide

/-- A delivered event closes its owed task `delivered`, and a taken report closes its run's `advanced`. -/
theorem close_only_at_outcome_coverage :
    (step (owing (at_ 2) (owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Delivered) ∧
    (step (owing (at_ 1) (owedAt 1 Planner "p")) (NewReport 200 planner)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Advanced) := by
  decide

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
  decide

/-- Once the agent is free, an agent-available fact of the generation, or the start's work point,
closes the held start `started`. -/
theorem start_close_coverage :
    (step freed (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) ∧
    (step freed startPoint).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.episode == 1 &&
        f.close.outcome == Core.Started) := by
  decide

/-- An agent-available fact of the generation that finds a held start stale moots it by its word: task `a` gone from
`waiting`, its start (episode 1) is mooted `task_withdrawn`. -/
theorem start_moot_coverage :
    (step { waiting with tasks := waiting.tasks.filter (·.id != "a") } (NewAgentAvailable 300 3)).2.any
      (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 1 &&
        f.moot.by_ == Core.TaskWithdrawn) := by
  decide

/-- C5 (d) as stated before the port: every work point changes nothing. -/
def OldWorkPointClosesNothing (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → stepFn s e = (s, [])

/-- The held start's work point, once its agent is free, closes the start and owes its task. -/
theorem start_point_refutes_old_work_point_contract : ¬ OldWorkPointClosesNothing step := by
  intro h
  have hr := congrArg (fun r => r.2.length) (h freed startPoint rfl)
  exact absurd hr (by decide)


/-- An `AwaitAgent` whose agent is busy holds the start it is handed: one `await_agent` and exactly one `Open`, a
start's. -/
theorem await_agent_coverage :
    (kinds (step busyAt2 (NewAwaitAgent 300 implStart)).2) = [EffectAwaitAgent, EffectOpen] ∧
    ((step busyAt2 (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 := by
  decide

/-- An `AwaitAgent` whose agent is free owes the start at once: one `owe_task` from the agent's wait and exactly
one `Open`, its step obligation, with no wait left behind. -/
theorem await_agent_free_coverage :
    (kinds (step (at_ 2) (NewAwaitAgent 300 implStart)).2) = [EffectOweTask, EffectOpen] ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.filter (·.kind == EffectOpen)).length = 1 ∧
    ((step (at_ 2) (NewAwaitAgent 300 implStart)).2.getD 0 default).owe.fromAgentWait = true ∧
    (step (at_ 2) (NewAwaitAgent 300 implStart)).1.agentWaiters = [] := by
  decide

/-- The same start handed over again while task `a` holds it: nothing changes. -/
theorem await_agent_again_coverage : step waiting heldAgain = (waiting, []) := by
  decide

/-- A settle before a start ends a run of another generation, withdrawing as run end the task still owed for it,
and leaves nothing owed for it. -/
theorem run_end_coverage :
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectMoot && f.moot.by_ == Core.RunEnd) ∧
    (step overRun startingElsewhere).2.any (fun f => f.kind == EffectEndStep && f.step.result == ResultStopped &&
      f.step.entry == 1) ∧
    (step overRun startingElsewhere).1.owed = [] := by
  decide

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Workflow.step_good' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_good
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
/-- info: 'Workflow.good_testing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms good_testing
/-- info: 'Workflow.Ok.endOverRuns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.endOverRuns
/-- info: 'Workflow.Ok.releaseHeldRetro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Ok.releaseHeldRetro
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
